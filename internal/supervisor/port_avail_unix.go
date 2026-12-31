//go:build !windows

package supervisor

import (
	"context"
	"net"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func checkExclusiveLoopback(port int, _ bool) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	lc := net.ListenConfig{Control: disableReuseAddrControl}
	ln, err := lc.Listen(context.Background(), "tcp4", addr)
	if err == nil {
		_ = ln.Close()
		return nil
	}
	if conn, dErr := net.DialTimeout("tcp4", addr, 50*time.Millisecond); dErr == nil {
		_ = conn.Close()
		return err
	}
	return nil
}

func disableReuseAddrControl(_, _ string, c syscall.RawConn) error {
	var setErr error
	if err := c.Control(func(fd uintptr) {
		setErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 0)
	}); err != nil {
		return err
	}
	return setErr
}
