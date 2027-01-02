//go:build windows

package community

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
)

const (
	lockfileFailImmediately = 0x00000001
	lockfileExclusiveLock   = 0x00000002
	errWinLockViolation     = syscall.Errno(33)
)

func unlockFileRange(fd uintptr) {
	var ol syscall.Overlapped
	_, _, _ = procUnlockFileEx.Call(fd, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
}

func withCredentialsLock(credsPath string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(credsPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(credsPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	var ol syscall.Overlapped
	r1, _, e1 := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r1 == 0 {
		return e1
	}
	defer unlockFileRange(f.Fd())
	return fn()
}

func withCredentialsLockContext(ctx context.Context, lockPath string, fn func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	backoff := 10 * time.Millisecond
	const maxBackoff = 50 * time.Millisecond
	const flags = lockfileExclusiveLock | lockfileFailImmediately
	for {
		var ol syscall.Overlapped
		r1, _, e1 := procLockFileEx.Call(f.Fd(), flags, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
		if r1 != 0 {
			defer unlockFileRange(f.Fd())
			return fn()
		}
		if !errors.Is(e1, errWinLockViolation) {
			return e1
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}
