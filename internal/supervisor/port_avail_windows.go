//go:build windows

package supervisor

import "syscall"

func disableReuseAddrControl(_, _ string, _ syscall.RawConn) error {
	return nil
}
