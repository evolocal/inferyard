package platforms

import (
	"net/netip"
)

// TCPSocketState identifies whether a probed TCP socket is listening or established.
type TCPSocketState uint8

const (
	TCPSocketListen TCPSocketState = iota + 1
	TCPSocketEstablished
)

// TCPSocket describes one TCP socket owned by a process.
type TCPSocket struct {
	PID        int
	State      TCPSocketState
	LocalIP    netip.Addr
	LocalPort  int
	RemoteIP   netip.Addr
	RemotePort int
}

// LoopbackClientOwner identifies a local process owning a loopback TCP client socket.
type LoopbackClientOwner struct {
	PID        int
	Command    string
	LocalIP    netip.Addr
	LocalPort  int
	RemoteIP   netip.Addr
	RemotePort int
}

// IsLoopbackAddr reports whether addr (unmapping IPv4-in-IPv6) is a loopback address.
func IsLoopbackAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// ListProcessTreeEstablishedTCP lists all ESTABLISHED TCP sockets held by pids.
func ListProcessTreeEstablishedTCP(pids []int) ([]TCPSocket, error) {
	all, err := ListProcessTreeTCPSockets(pids)
	if err != nil {
		return nil, err
	}
	out := make([]TCPSocket, 0, len(all))
	for _, s := range all {
		if s.State == TCPSocketEstablished {
			out = append(out, s)
		}
	}
	return out, nil
}
