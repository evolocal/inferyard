//go:build !windows

package supervisor

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func disableReuseAddrControl(_, _ string, c syscall.RawConn) error {
	var setErr error
	if err := c.Control(func(fd uintptr) {
		setErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 0)
	}); err != nil {
		return err
	}
	return setErr
}

func isExclusiveBindCollisionErr(_ error) bool {
	return false
}
