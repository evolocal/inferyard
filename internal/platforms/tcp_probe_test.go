package platforms

import (
	"net"
	"net/netip"
	"os"
	"runtime"
	"testing"
)

func TestIsLoopbackAddr(t *testing.T) {
	cases := []struct {
		addr netip.Addr
		want bool
	}{
		{netip.MustParseAddr("127.0.0.1"), true},
		{netip.MustParseAddr("127.0.1.5"), true},
		{netip.MustParseAddr("::1"), true},
		{netip.MustParseAddr("::ffff:127.0.0.1"), true},
		{netip.MustParseAddr("192.168.1.10"), false},
		{netip.MustParseAddr("10.0.0.2"), false},
		{netip.MustParseAddr("0.0.0.0"), false},
		{netip.Addr{}, false},
	}
	for _, tc := range cases {
		if got := IsLoopbackAddr(tc.addr); got != tc.want {
			t.Errorf("IsLoopbackAddr(%v) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestNativeTCPSocketProbeAndLoopbackOwner(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skipf("native TCP probe not implemented on %s", runtime.GOOS)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, aErr := ln.Accept()
		if aErr == nil {
			accepted <- conn
		}
	}()

	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	serverConn := <-accepted
	defer serverConn.Close()

	clientPort := client.LocalAddr().(*net.TCPAddr).Port
	selfPID := os.Getpid()

	sockets, err := ListProcessTreeTCPSockets([]int{selfPID})
	if err != nil {
		t.Fatalf("ListProcessTreeTCPSockets failed on %s: %v", runtime.GOOS, err)
	}
	sawListen, sawEstab := false, false
	for _, s := range sockets {
		if s.LocalPort == port && s.State == TCPSocketListen {
			sawListen = true
		}
		if s.LocalPort == port && s.State == TCPSocketEstablished && s.RemotePort == clientPort {
			sawEstab = true
		}
	}
	if !sawListen || !sawEstab {
		t.Fatalf("expected LISTEN and ESTABLISHED on port %d (clientPort=%d), got listen=%v estab=%v sockets=%+v", port, clientPort, sawListen, sawEstab, sockets)
	}

	owners, complete := FindLoopbackTCPClientOwners(port, map[int]bool{clientPort: true}, nil)
	if !complete {
		t.Fatalf("FindLoopbackTCPClientOwners incomplete on %s: owners=%+v", runtime.GOOS, owners)
	}
	found := false
	for _, o := range owners {
		if o.LocalPort == clientPort && o.PID == selfPID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected owner PID %d for clientPort %d, got owners=%+v", selfPID, clientPort, owners)
	}
}
