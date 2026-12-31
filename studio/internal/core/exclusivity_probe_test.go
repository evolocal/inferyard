package core

import (
	"context"
	"net/netip"
	"os"
	"slices"
	"testing"

	"inferyard/internal/platforms"
)

func stubExclusivityProbeDeps(t *testing.T, socketsFor func([]int) []platforms.TCPSocket, owners func(int, map[int]bool, map[int]bool) ([]platforms.LoopbackClientOwner, bool)) {
	t.Helper()
	origList, origDesc, origOwners := listProcessTreeTCPSocketsFunc, descendantPIDsFunc, findLoopbackTCPClientOwnersFunc
	t.Cleanup(func() {
		listProcessTreeTCPSocketsFunc, descendantPIDsFunc, findLoopbackTCPClientOwnersFunc = origList, origDesc, origOwners
	})
	listProcessTreeTCPSocketsFunc = func(pids []int) ([]platforms.TCPSocket, error) { return socketsFor(pids), nil }
	descendantPIDsFunc = func(int) []int { return nil }
	findLoopbackTCPClientOwnersFunc = func(port int, want, exclude map[int]bool) ([]platforms.LoopbackClientOwner, bool) {
		if owners == nil {
			return nil, true
		}
		return owners(port, want, exclude)
	}
}

func TestProbeServerPortNativeExcludesOwnNonLoopbackConnections(t *testing.T) {
	const serverPID, port = 4242, 8080
	selfPID := os.Getpid()
	lanIP, lanPeer := netip.MustParseAddr("192.168.1.50"), netip.MustParseAddr("192.168.1.99")
	lo := netip.MustParseAddr("127.0.0.1")
	cases := []struct {
		name         string
		serverConns  []platforms.TCPSocket
		ownConns     []platforms.TCPSocket
		wantStatus   string
		wantContains string
	}{
		{
			name: "own LAN connection is exclusive",
			serverConns: []platforms.TCPSocket{
				{PID: serverPID, State: platforms.TCPSocketListen, LocalIP: lanIP, LocalPort: port},
				{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: lanIP, LocalPort: port, RemoteIP: lanIP, RemotePort: 51234},
			},
			ownConns: []platforms.TCPSocket{
				{PID: selfPID, State: platforms.TCPSocketEstablished, LocalIP: lanIP, LocalPort: 51234, RemoteIP: lanIP, RemotePort: port},
			},
			wantStatus: ExclusivityExclusive,
		},
		{
			name: "own IPv4-mapped IPv6 LAN connection is exclusive",
			serverConns: []platforms.TCPSocket{
				{PID: serverPID, State: platforms.TCPSocketListen, LocalIP: netip.MustParseAddr("::ffff:192.168.1.50"), LocalPort: port},
				{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: netip.MustParseAddr("::ffff:192.168.1.50"), LocalPort: port, RemoteIP: netip.MustParseAddr("::ffff:192.168.1.50"), RemotePort: 51235},
			},
			ownConns: []platforms.TCPSocket{
				{PID: selfPID, State: platforms.TCPSocketEstablished, LocalIP: lanIP, LocalPort: 51235, RemoteIP: lanIP, RemotePort: port},
			},
			wantStatus: ExclusivityExclusive,
		},
		{
			name: "other LAN client with same source port as own connection stays external",
			serverConns: []platforms.TCPSocket{
				{PID: serverPID, State: platforms.TCPSocketListen, LocalIP: lanIP, LocalPort: port},
				{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: lanIP, LocalPort: port, RemoteIP: lanIP, RemotePort: 51234},
				{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: lanIP, LocalPort: port, RemoteIP: lanPeer, RemotePort: 51234},
			},
			ownConns: []platforms.TCPSocket{
				{PID: selfPID, State: platforms.TCPSocketEstablished, LocalIP: lanIP, LocalPort: 51234, RemoteIP: lanIP, RemotePort: port},
			},
			wantStatus:   ExclusivityExternal,
			wantContains: "LAN (192.168.1.99)",
		},
		{
			name: "other LAN client stays external",
			serverConns: []platforms.TCPSocket{
				{PID: serverPID, State: platforms.TCPSocketListen, LocalIP: lanIP, LocalPort: port},
				{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: lanIP, LocalPort: port, RemoteIP: lanPeer, RemotePort: 60000},
			},
			wantStatus:   ExclusivityExternal,
			wantContains: "LAN (192.168.1.99)",
		},
		{
			name: "own loopback connection stays exclusive",
			serverConns: []platforms.TCPSocket{
				{PID: serverPID, State: platforms.TCPSocketListen, LocalIP: lo, LocalPort: port},
				{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: lo, LocalPort: port, RemoteIP: lo, RemotePort: 51236},
			},
			ownConns: []platforms.TCPSocket{
				{PID: selfPID, State: platforms.TCPSocketEstablished, LocalIP: lo, LocalPort: 51236, RemoteIP: lo, RemotePort: port},
			},
			wantStatus: ExclusivityExclusive,
		},
		{
			name: "unmatched loopback connection stays external",
			serverConns: []platforms.TCPSocket{
				{PID: serverPID, State: platforms.TCPSocketListen, LocalIP: lo, LocalPort: port},
				{PID: serverPID, State: platforms.TCPSocketEstablished, LocalIP: lo, LocalPort: port, RemoteIP: lo, RemotePort: 59999},
			},
			wantStatus:   ExclusivityExternal,
			wantContains: "127.0.0.1:59999",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubExclusivityProbeDeps(t, func(pids []int) []platforms.TCPSocket {
				if slices.Contains(pids, serverPID) && !slices.Contains(pids, selfPID) {
					return tc.serverConns
				}
				return tc.ownConns
			}, nil)
			probe, resolved, _ := probeServerPortNative(port, []int{serverPID})
			if !resolved {
				t.Fatalf("probeServerPortNative resolved=false")
			}
			if probe.Status != tc.wantStatus {
				t.Fatalf("status=%q want %q (probe=%+v)", probe.Status, tc.wantStatus, probe)
			}
			if tc.wantContains != "" && !slices.Contains(probe.Clients, tc.wantContains) {
				t.Fatalf("clients=%v want entry %q", probe.Clients, tc.wantContains)
			}
		})
	}
}

func TestRunExclusivityTrackerRequiresConsecutiveExternalHits(t *testing.T) {
	origProbe := probePortFunc
	t.Cleanup(func() { probePortFunc = origProbe })
	seq := []string{ExclusivityExternal, ExclusivityExclusive, ExclusivityExternal, ExclusivityExternal}
	idx := 0
	probePortFunc = func(context.Context, int, []int) ExternalConnProbe {
		st := seq[min(idx, len(seq)-1)]
		idx++
		return ExternalConnProbe{Status: st, Port: 8080, Clients: []string{"PID 9999"}}
	}
	tr := &runExclusivityTracker{service: &Service{}, port: 8080}
	entry := &runEntry{}
	want := []string{ExclusivityExclusive, ExclusivityExclusive, ExclusivityExclusive, ExclusivityExternal}
	for i, w := range want {
		tr.probeNow(context.Background(), entry)
		tr.mu.Lock()
		got, ev := tr.status, tr.evidence
		tr.mu.Unlock()
		if got != w {
			t.Fatalf("probe %d: status=%q want %q", i+1, got, w)
		}
		if (ev != nil) != (w == ExclusivityExternal) {
			t.Fatalf("probe %d: evidence=%v want present=%v", i+1, ev != nil, w == ExclusivityExternal)
		}
	}
}
