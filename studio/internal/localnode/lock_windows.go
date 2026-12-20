//go:build windows

package localnode

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const maxSunPath, winErrLockViolation = 108, syscall.Errno(33)

var procLockEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func AcquireExclusiveLock(lockPath string) (*InstanceLock, error) {
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock: %w", err)
	}
	var ov syscall.Overlapped
	if r1, _, callErr := procLockEx.Call(f.Fd(), 0x3, 0, 1, 0, uintptr(unsafe.Pointer(&ov))); r1 == 0 {
		_ = f.Close()
		if errors.Is(callErr, winErrLockViolation) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("lock instance file: %w", callErr)
	}
	return &InstanceLock{file: f}, nil
}
func chmodSocket(string) error          { return nil }
func ensurePrivateDir(dir string) error { return os.MkdirAll(dir, 0o700) }
