//go:build windows

package supervisor

import (
	"context"
	"errors"
	"net"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	soExclusiveAddrUse       = ^windows.SO_REUSEADDR
	tcpTableOwnerPIDListener = 3
)

var procGetExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func checkExclusiveLoopback(port int, lanAccess bool) error {
	conflict, tableErr := windowsHasConflictingTCPListener(port, lanAccess)
	if conflict {
		return windows.WSAEADDRINUSE
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	lc := net.ListenConfig{Control: disableReuseAddrControl}
	ln, err := lc.Listen(context.Background(), "tcp4", addr)
	if err == nil {
		_ = ln.Close()
		if tableErr != nil {
			if conn, dErr := net.DialTimeout("tcp4", addr, 50*time.Millisecond); dErr == nil {
				_ = conn.Close()
				return windows.WSAEADDRINUSE
			}
		}
		return nil
	}
	if errors.Is(err, windows.WSAEACCES) {
		return err
	}
	if conn, dErr := net.DialTimeout("tcp4", addr, 50*time.Millisecond); dErr == nil {
		_ = conn.Close()
		return err
	}
	return nil
}

func windowsHasConflictingTCPListener(port int, lanAccess bool) (bool, error) {
	v4Buf, v4Err := queryExtendedTCPTable(windows.AF_INET)
	if v4Err == nil && tcpv4ListenerConflicts(v4Buf, port, lanAccess) {
		return true, nil
	}
	v6Buf, v6Err := queryExtendedTCPTable(windows.AF_INET6)
	if v6Err == nil && tcpv6ListenerConflicts(v6Buf, port, lanAccess) {
		return true, nil
	}
	return false, errors.Join(v4Err, v6Err)
}

func queryExtendedTCPTable(family uint32) ([]byte, error) {
	if err := procGetExtendedTCPTable.Find(); err != nil {
		return nil, err
	}
	var size uint32
	r1, _, _ := procGetExtendedTCPTable.Call(
		0,
		uintptr(unsafe.Pointer(&size)),
		0,
		uintptr(family),
		uintptr(tcpTableOwnerPIDListener),
		0,
	)
	if r1 == 0 {
		return nil, nil
	}
	if r1 != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) || size == 0 {
		return nil, windows.Errno(r1)
	}
	for attempt := range 4 {
		if attempt > 0 {
			size += 4096
		}
		buf := make([]byte, size)
		r1, _, _ = procGetExtendedTCPTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			0,
			uintptr(family),
			uintptr(tcpTableOwnerPIDListener),
			0,
		)
		if r1 == 0 {
			return buf, nil
		}
		if r1 != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) || size == 0 {
			return nil, windows.Errno(r1)
		}
	}
	return nil, windows.ERROR_INSUFFICIENT_BUFFER
}

func disableReuseAddrControl(_, _ string, c syscall.RawConn) error {
	var setErr error
	if err := c.Control(func(fd uintptr) {
		setErr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, soExclusiveAddrUse, 1)
	}); err != nil {
		return err
	}
	return setErr
}
