package supervisor

import (
	"net"
	"testing"
)

func TestCheckLoopbackPortAvailableDetectsWildcardDualStackCollision(t *testing.T) {
	wildLn, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatalf("listen wildcard: %v", err)
	}
	wildPort := wildLn.Addr().(*net.TCPAddr).Port
	if IsLoopbackPortAvailable(wildPort, false) {
		_ = wildLn.Close()
		t.Fatalf("IsLoopbackPortAvailable(%d) = true while wildcard listener active", wildPort)
	}
	if _, err := ReserveLoopbackPort(wildPort); err == nil {
		_ = wildLn.Close()
		t.Fatalf("ReserveLoopbackPort(%d) succeeded while wildcard listener active", wildPort)
	}
	_ = wildLn.Close()

	loopLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	loopPort := loopLn.Addr().(*net.TCPAddr).Port
	if IsLoopbackPortAvailable(loopPort, false) {
		_ = loopLn.Close()
		t.Fatalf("IsLoopbackPortAvailable(%d) = true while 127.0.0.1 listener active", loopPort)
	}
	_ = loopLn.Close()

	freePort, err := ReserveLoopbackPort(0)
	if err != nil || freePort <= 0 {
		t.Fatalf("ReserveLoopbackPort(0) = (%d, %v)", freePort, err)
	}
	if !IsLoopbackPortAvailable(freePort, false) {
		t.Fatalf("IsLoopbackPortAvailable(%d) = false for free port", freePort)
	}
}
