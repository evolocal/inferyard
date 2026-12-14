//go:build darwin || linux

package platforms

import (
	"errors"
	"os"
	"syscall"
)

func gracefulCloseProcessPlatform(pid int) error {
	if pid <= 1 {
		return os.ErrInvalid
	}
	err := syscall.Kill(pid, syscall.SIGTERM)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrNotExist
	}
	if errors.Is(err, syscall.EPERM) {
		return os.ErrPermission
	}
	return err
}
