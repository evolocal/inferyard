//go:build windows

package platforms

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winTCPAFInet            uint32 = 2
	winTCPAFInet6           uint32 = 23
	winTCPTableOwnerPIDAll  uint32 = 5
	winTCPMIBStateListen    uint32 = 2
	winTCPMIBStateEstab     uint32 = 5
	winTCP4RowSize                 = 24
	winTCP6RowSize                 = 56
)

var (
	winTCPIphlpapi             = windows.NewLazySystemDLL("iphlpapi.dll")
	winTCPProcGetExtendedTable = winTCPIphlpapi.NewProc("GetExtendedTcpTable")
)

// ListProcessTreeTCPSockets lists LISTEN and ESTABLISHED TCP sockets held by pids via GetExtendedTcpTable.
func ListProcessTreeTCPSockets(pids []int) ([]TCPSocket, error) {
	pidSet := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if pid > 0 {
			pidSet[pid] = struct{}{}
		}
	}
	return listWindowsTCPSockets(pidSet, nil)
}

// FindLoopbackTCPClientOwners locates local processes owning loopback TCP client sockets
// connecting to port from clientPorts via GetExtendedTcpTable.
func FindLoopbackTCPClientOwners(port int, clientPorts map[int]bool, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	if port <= 0 || len(clientPorts) == 0 {
		return nil, false
	}
	socks, err := listWindowsTCPSockets(nil, excludePIDs)
	if err != nil {
		return nil, false
	}
	remaining := make(map[int]bool, len(clientPorts))
	for p := range clientPorts {
		remaining[p] = true
	}
	var owners []LoopbackClientOwner
	for _, sock := range socks {
		if sock.State != TCPSocketEstablished || sock.RemotePort != port || !IsLoopbackAddr(sock.RemoteIP) {
			continue
		}
		if !clientPorts[sock.LocalPort] {
			continue
		}
		owners = append(owners, LoopbackClientOwner{
			PID:        sock.PID,
			LocalIP:    sock.LocalIP,
			LocalPort:  sock.LocalPort,
			RemoteIP:   sock.RemoteIP,
			RemotePort: sock.RemotePort,
		})
		delete(remaining, sock.LocalPort)
	}
	return owners, len(remaining) == 0 && len(owners) > 0
}

func listWindowsTCPSockets(includePIDs map[int]struct{}, excludePIDs map[int]bool) ([]TCPSocket, error) {
	var out []TCPSocket
	v4Buf, ok4 := fetchWindowsTCPTable(winTCPAFInet)
	if !ok4 {
		return nil, errors.New("windows tcp4 table unavailable")
	}
	out = appendWindowsTCP4Sockets(out, v4Buf, includePIDs, excludePIDs)
	if v6Buf, ok6 := fetchWindowsTCPTable(winTCPAFInet6); ok6 {
		out = appendWindowsTCP6Sockets(out, v6Buf, includePIDs, excludePIDs)
	}
	return out, nil
}

func fetchWindowsTCPTable(af uint32) ([]byte, bool) {
	var size uint32
	r, _, _ := winTCPProcGetExtendedTable.Call(0, uintptr(unsafe.Pointer(&size)), 0, uintptr(af), uintptr(winTCPTableOwnerPIDAll), 0)
	switch windows.Errno(r) {
	case windows.NO_ERROR, windows.ERROR_NO_DATA:
		return nil, true
	case windows.ERROR_INSUFFICIENT_BUFFER:
	default:
		return nil, false
	}
	for range 6 {
		if size < 4 {
			return nil, true
		}
		buf := make([]byte, size)
		r, _, _ = winTCPProcGetExtendedTable.Call(
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, uintptr(af), uintptr(winTCPTableOwnerPIDAll), 0,
		)
		if windows.Errno(r) == windows.NO_ERROR {
			return buf, true
		}
		if windows.Errno(r) == windows.ERROR_NO_DATA {
			return nil, true
		}
		if windows.Errno(r) != windows.ERROR_INSUFFICIENT_BUFFER {
			return nil, false
		}
	}
	return nil, false
}

func windowsPIDIncluded(pid int, includePIDs map[int]struct{}, excludePIDs map[int]bool) bool {
	if pid <= 0 {
		return false
	}
	if includePIDs != nil {
		_, ok := includePIDs[pid]
		return ok
	}
	return !excludePIDs[pid]
}

func decodeWindowsTCPState(raw uint32) (TCPSocketState, bool) {
	switch raw {
	case winTCPMIBStateListen:
		return TCPSocketListen, true
	case winTCPMIBStateEstab:
		return TCPSocketEstablished, true
	default:
		return 0, false
	}
}

func appendWindowsTCP4Sockets(out []TCPSocket, buf []byte, includePIDs map[int]struct{}, excludePIDs map[int]bool) []TCPSocket {
	if len(buf) < 4 {
		return out
	}
	count := uint64(binary.LittleEndian.Uint32(buf[0:4]))
	if 4+count*winTCP4RowSize > uint64(len(buf)) {
		return out
	}
	for i := uint64(0); i < count; i++ {
		row := buf[4+i*winTCP4RowSize : 4+(i+1)*winTCP4RowSize]
		state, ok := decodeWindowsTCPState(binary.LittleEndian.Uint32(row[0:4]))
		if !ok {
			continue
		}
		pid := int(binary.LittleEndian.Uint32(row[20:24]))
		if !windowsPIDIncluded(pid, includePIDs, excludePIDs) {
			continue
		}
		lport := int(binary.BigEndian.Uint16(row[8:10]))
		if lport < 1 || lport > 65535 {
			continue
		}
		var l4 [4]byte
		copy(l4[:], row[4:8])
		if state == TCPSocketListen {
			out = append(out, TCPSocket{PID: pid, State: state, LocalIP: netip.AddrFrom4(l4), LocalPort: lport})
			continue
		}
		rport := int(binary.BigEndian.Uint16(row[16:18]))
		if rport < 1 || rport > 65535 {
			continue
		}
		var r4 [4]byte
		copy(r4[:], row[12:16])
		out = append(out, TCPSocket{
			PID: pid, State: state, LocalIP: netip.AddrFrom4(l4), LocalPort: lport,
			RemoteIP: netip.AddrFrom4(r4), RemotePort: rport,
		})
	}
	return out
}

func appendWindowsTCP6Sockets(out []TCPSocket, buf []byte, includePIDs map[int]struct{}, excludePIDs map[int]bool) []TCPSocket {
	if len(buf) < 4 {
		return out
	}
	count := uint64(binary.LittleEndian.Uint32(buf[0:4]))
	if 4+count*winTCP6RowSize > uint64(len(buf)) {
		return out
	}
	for i := uint64(0); i < count; i++ {
		row := buf[4+i*winTCP6RowSize : 4+(i+1)*winTCP6RowSize]
		state, ok := decodeWindowsTCPState(binary.LittleEndian.Uint32(row[48:52]))
		if !ok {
			continue
		}
		pid := int(binary.LittleEndian.Uint32(row[52:56]))
		if !windowsPIDIncluded(pid, includePIDs, excludePIDs) {
			continue
		}
		lport := int(binary.BigEndian.Uint16(row[20:22]))
		if lport < 1 || lport > 65535 {
			continue
		}
		var l16 [16]byte
		copy(l16[:], row[0:16])
		if state == TCPSocketListen {
			out = append(out, TCPSocket{PID: pid, State: state, LocalIP: netip.AddrFrom16(l16), LocalPort: lport})
			continue
		}
		rport := int(binary.BigEndian.Uint16(row[44:46]))
		if rport < 1 || rport > 65535 {
			continue
		}
		var r16 [16]byte
		copy(r16[:], row[24:40])
		out = append(out, TCPSocket{
			PID: pid, State: state, LocalIP: netip.AddrFrom16(l16), LocalPort: lport,
			RemoteIP: netip.AddrFrom16(r16), RemotePort: rport,
		})
	}
	return out
}
