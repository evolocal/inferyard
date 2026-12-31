package supervisor

import (
	"encoding/binary"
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

func TestTCPListenerTableConflictParsing(t *testing.T) {
	v4 := make([]byte, mibTableHeaderSize+2*mibTCPRowOwnerPIDSize)
	binary.LittleEndian.PutUint32(v4[0:4], 2)
	r0 := v4[mibTableHeaderSize:]
	binary.LittleEndian.PutUint32(r0[0:4], mibTCPStateListen)
	copy(r0[4:8], []byte{192, 168, 1, 10})
	binary.BigEndian.PutUint16(r0[8:10], 8080)
	r1 := v4[mibTableHeaderSize+mibTCPRowOwnerPIDSize:]
	binary.LittleEndian.PutUint32(r1[0:4], mibTCPStateListen)
	copy(r1[4:8], []byte{127, 0, 0, 1})
	binary.BigEndian.PutUint16(r1[8:10], 9090)

	if tcpv4ListenerConflicts(v4, 8080, false) {
		t.Fatalf("non-loopback IPv4 listener should not conflict with loopback-only bind")
	}
	if !tcpv4ListenerConflicts(v4, 8080, true) {
		t.Fatalf("non-loopback IPv4 listener must conflict with LAN wildcard bind")
	}
	if !tcpv4ListenerConflicts(v4, 9090, false) {
		t.Fatalf("127.0.0.1 IPv4 listener must conflict with loopback bind")
	}

	v6 := make([]byte, mibTableHeaderSize+2*mibTCP6RowOwnerPIDSize)
	binary.LittleEndian.PutUint32(v6[0:4], 2)
	w0 := v6[mibTableHeaderSize:]
	copy(w0[0:16], net.IPv6unspecified)
	binary.BigEndian.PutUint16(w0[20:22], 64178)
	binary.LittleEndian.PutUint32(w0[48:52], mibTCPStateListen)
	w1 := v6[mibTableHeaderSize+mibTCP6RowOwnerPIDSize:]
	copy(w1[0:16], net.IPv6loopback)
	binary.BigEndian.PutUint16(w1[20:22], 64179)
	binary.LittleEndian.PutUint32(w1[48:52], 11)

	if !tcpv6ListenerConflicts(v6, 64178, false) {
		t.Fatalf("[::] dual-stack IPv6 listener must conflict with loopback bind")
	}
	if tcpv6ListenerConflicts(v6, 64179, false) {
		t.Fatalf("non-LISTEN IPv6 TIME_WAIT entry must not conflict")
	}
	if tcpv6ListenerConflicts(v6[:10], 64178, false) {
		t.Fatalf("truncated table must not panic or report false conflict")
	}
}
