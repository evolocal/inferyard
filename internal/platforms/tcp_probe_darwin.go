//go:build darwin

package platforms

import (
	"bytes"
	"encoding/binary"
	"math"
	"net/netip"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	darwinTCPProcPIDListFDs      int32  = 1
	darwinTCPProcPIDFDSocketInfo int32  = 3
	darwinTCPFDTypeSocket        uint32 = 2
	darwinTCPSockInfoTCP         int32  = 2
	darwinTCPStateListen         int32  = 1
	darwinTCPStateEstablished    int32  = 4
	darwinTCPIniIPv4             uint8  = 0x1
	darwinTCPIniIPv6             uint8  = 0x2
	darwinTCPAFInet              int32  = 2
	darwinTCPAFInet6             int32  = 30
	darwinTCPFDInfoSize                 = 8
	darwinTCPSocketFDInfoSize    int32  = 792
	darwinTCPOffSOIFamily               = 184
	darwinTCPOffSOIKind                 = 256
	darwinTCPOffInsiFPort               = 264
	darwinTCPOffInsiLPort               = 268
	darwinTCPOffInsiVFlag               = 288
	darwinTCPOffInsiFAddr6              = 296
	darwinTCPOffInsiFAddr4              = 308
	darwinTCPOffInsiLAddr6              = 312
	darwinTCPOffInsiLAddr4              = 324
	darwinTCPOffTCPSIState              = 344
)

type darwinTCPFDInfo struct {
	FD     int32
	FDType uint32
}

type darwinTCPLibproc struct {
	pidinfo   func(pid int32, flavor int32, arg uint64, buf unsafe.Pointer, size int32) int32
	pidfdinfo func(pid int32, fd int32, flavor int32, buf unsafe.Pointer, size int32) int32
	listpids  func(kind uint32, typeinfo uint32, buf unsafe.Pointer, bufsize int32) int32
}

var loadDarwinTCPLibproc = sync.OnceValues(func() (darwinTCPLibproc, error) {
	handle, err := purego.Dlopen("/usr/lib/libproc.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return darwinTCPLibproc{}, err
	}
	var fn darwinTCPLibproc
	purego.RegisterLibFunc(&fn.pidinfo, handle, "proc_pidinfo")
	purego.RegisterLibFunc(&fn.pidfdinfo, handle, "proc_pidfdinfo")
	purego.RegisterLibFunc(&fn.listpids, handle, "proc_listpids")
	return fn, nil
})

// ListProcessTreeTCPSockets lists LISTEN and ESTABLISHED TCP sockets held by pids via libproc.
func ListProcessTreeTCPSockets(pids []int) ([]TCPSocket, error) {
	fn, err := loadDarwinTCPLibproc()
	if err != nil {
		return nil, err
	}
	var out []TCPSocket
	for _, pid := range pids {
		if pid <= 0 || pid > math.MaxInt32 {
			continue
		}
		conns, pErr := darwinPIDTCPSockets(fn, pid)
		if pErr != nil {
			continue
		}
		out = append(out, conns...)
	}
	return out, nil
}

// FindLoopbackTCPClientOwners locates local processes owning loopback TCP client sockets
// connecting to port from clientPorts using libproc without spawning lsof.
func FindLoopbackTCPClientOwners(port int, clientPorts map[int]bool, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	if port <= 0 || len(clientPorts) == 0 {
		return nil, false
	}
	fn, err := loadDarwinTCPLibproc()
	if err != nil {
		return nil, false
	}
	allPIDs, err := darwinListAllPIDsTCP(fn)
	if err != nil {
		return nil, false
	}
	remaining := make(map[int]bool, len(clientPorts))
	for p := range clientPorts {
		remaining[p] = true
	}
	var owners []LoopbackClientOwner
	var sockBuf [darwinTCPSocketFDInfoSize]byte
	for _, rawPID := range allPIDs {
		pid := int(rawPID)
		if pid <= 0 || excludePIDs[pid] {
			continue
		}
		fds, err := darwinListPIDFDsTCP(fn, rawPID)
		if err != nil {
			continue
		}
		cmdName := ""
		for _, fd := range fds {
			if fd.FDType != darwinTCPFDTypeSocket {
				continue
			}
			n := fn.pidfdinfo(rawPID, fd.FD, darwinTCPProcPIDFDSocketInfo, unsafe.Pointer(&sockBuf[0]), darwinTCPSocketFDInfoSize)
			if n < darwinTCPSocketFDInfoSize {
				continue
			}
			sock, ok := parseDarwinTCPSocket(pid, sockBuf[:])
			if !ok || sock.State != TCPSocketEstablished || sock.RemotePort != port || !IsLoopbackAddr(sock.RemoteIP) {
				continue
			}
			if !clientPorts[sock.LocalPort] {
				continue
			}
			if cmdName == "" {
				cmdName = darwinProcessShortName(fn, rawPID)
			}
			owners = append(owners, LoopbackClientOwner{
				PID:        pid,
				Command:    cmdName,
				LocalIP:    sock.LocalIP,
				LocalPort:  sock.LocalPort,
				RemoteIP:   sock.RemoteIP,
				RemotePort: sock.RemotePort,
			})
			delete(remaining, sock.LocalPort)
		}
		if len(remaining) == 0 {
			break
		}
	}
	return owners, len(remaining) == 0 && len(owners) > 0
}

func darwinListAllPIDsTCP(fn darwinTCPLibproc) ([]int32, error) {
	capBytes := fn.listpids(darwinProcAllPIDs, 0, nil, 0)
	if capBytes <= 0 {
		return nil, syscall.ESRCH
	}
	count := int(capBytes)/4 + 128
	buf := make([]int32, count)
	got := fn.listpids(darwinProcAllPIDs, 0, unsafe.Pointer(&buf[0]), int32(len(buf)*4))
	if got <= 0 {
		return nil, syscall.ESRCH
	}
	n := min(int(got)/4, len(buf))
	return buf[:n], nil
}

func darwinProcessShortName(fn darwinTCPLibproc, pid int32) string {
	var info darwinProcBSDInfo
	size := int32(unsafe.Sizeof(info))
	if fn.pidinfo(pid, darwinProcPIDTBSDInfo, 0, unsafe.Pointer(&info), size) != size {
		return ""
	}
	if name := cStringBytes(info.Name[:]); name != "" {
		return name
	}
	return cStringBytes(info.Comm[:])
}

func cStringBytes(raw []byte) string {
	if idx := bytes.IndexByte(raw, 0); idx >= 0 {
		raw = raw[:idx]
	}
	return string(bytes.TrimSpace(raw))
}

func darwinPIDTCPSockets(fn darwinTCPLibproc, pid int) ([]TCPSocket, error) {
	fds, err := darwinListPIDFDsTCP(fn, int32(pid))
	if err != nil {
		return nil, err
	}
	var buf [darwinTCPSocketFDInfoSize]byte
	var out []TCPSocket
	for _, fd := range fds {
		if fd.FDType != darwinTCPFDTypeSocket {
			continue
		}
		n := fn.pidfdinfo(int32(pid), fd.FD, darwinTCPProcPIDFDSocketInfo, unsafe.Pointer(&buf[0]), darwinTCPSocketFDInfoSize)
		if n < darwinTCPSocketFDInfoSize {
			continue
		}
		if sock, ok := parseDarwinTCPSocket(pid, buf[:]); ok {
			out = append(out, sock)
		}
	}
	return out, nil
}

func darwinListPIDFDsTCP(fn darwinTCPLibproc, pid int32) ([]darwinTCPFDInfo, error) {
	capBytes := fn.pidinfo(pid, darwinTCPProcPIDListFDs, 0, nil, 0)
	if capBytes <= 0 {
		return nil, syscall.ESRCH
	}
	count := int(capBytes)/darwinTCPFDInfoSize + 16
	fds := make([]darwinTCPFDInfo, count)
	got := fn.pidinfo(pid, darwinTCPProcPIDListFDs, 0, unsafe.Pointer(&fds[0]), int32(len(fds)*darwinTCPFDInfoSize))
	if got <= 0 {
		return nil, nil
	}
	return fds[:int(got)/darwinTCPFDInfoSize], nil
}

func parseDarwinTCPSocket(pid int, buf []byte) (TCPSocket, bool) {
	if len(buf) < int(darwinTCPSocketFDInfoSize) {
		return TCPSocket{}, false
	}
	if int32(binary.LittleEndian.Uint32(buf[darwinTCPOffSOIKind:darwinTCPOffSOIKind+4])) != darwinTCPSockInfoTCP {
		return TCPSocket{}, false
	}
	rawState := int32(binary.LittleEndian.Uint32(buf[darwinTCPOffTCPSIState:darwinTCPOffTCPSIState+4]))
	var state TCPSocketState
	switch rawState {
	case darwinTCPStateListen:
		state = TCPSocketListen
	case darwinTCPStateEstablished:
		state = TCPSocketEstablished
	default:
		return TCPSocket{}, false
	}
	lport := int(binary.BigEndian.Uint16(buf[darwinTCPOffInsiLPort : darwinTCPOffInsiLPort+2]))
	if lport < 1 || lport > 65535 {
		return TCPSocket{}, false
	}
	localIP, _ := parseDarwinInsiAddr(buf, darwinTCPOffInsiLAddr4, darwinTCPOffInsiLAddr6)
	if state == TCPSocketListen {
		return TCPSocket{PID: pid, State: state, LocalIP: localIP, LocalPort: lport}, true
	}
	fport := int(binary.BigEndian.Uint16(buf[darwinTCPOffInsiFPort : darwinTCPOffInsiFPort+2]))
	if fport < 1 || fport > 65535 {
		return TCPSocket{}, false
	}
	remoteIP, ok := parseDarwinInsiAddr(buf, darwinTCPOffInsiFAddr4, darwinTCPOffInsiFAddr6)
	if !ok {
		return TCPSocket{}, false
	}
	return TCPSocket{
		PID:        pid,
		State:      state,
		LocalIP:    localIP,
		LocalPort:  lport,
		RemoteIP:   remoteIP,
		RemotePort: fport,
	}, true
}

func parseDarwinInsiAddr(buf []byte, off4, off6 int) (netip.Addr, bool) {
	family := int32(binary.LittleEndian.Uint32(buf[darwinTCPOffSOIFamily : darwinTCPOffSOIFamily+4]))
	vflag := buf[darwinTCPOffInsiVFlag]
	switch family {
	case darwinTCPAFInet:
		if vflag != 0 && vflag&darwinTCPIniIPv4 == 0 {
			return netip.Addr{}, false
		}
		var b4 [4]byte
		copy(b4[:], buf[off4:off4+4])
		return netip.AddrFrom4(b4), true
	case darwinTCPAFInet6:
		if vflag&darwinTCPIniIPv6 != 0 {
			var b16 [16]byte
			copy(b16[:], buf[off6:off6+16])
			return netip.AddrFrom16(b16), true
		}
		if vflag&darwinTCPIniIPv4 != 0 {
			var b4 [4]byte
			copy(b4[:], buf[off4:off4+4])
			return netip.AddrFrom4(b4), true
		}
	}
	return netip.Addr{}, false
}
