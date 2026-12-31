//go:build windows

package supervisor

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

const soExclusiveAddrUse = ^windows.SO_REUSEADDR

func disableReuseAddrControl(_, _ string, c syscall.RawConn) error {
	var setErr error
	if err := c.Control(func(fd uintptr) {
		setErr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, soExclusiveAddrUse, 1)
	}); err != nil {
		return err
	}
	return setErr
}

func isExclusiveBindCollisionErr(err error) bool {
	return errors.Is(err, windows.WSAEACCES)
}
