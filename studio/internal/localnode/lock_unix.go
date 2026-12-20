//go:build darwin || linux

package localnode

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

const maxSunPath = 104

func AcquireExclusiveLock(lockPath string) (*InstanceLock, error) {
	fd, err := syscall.Open(lockPath, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock: %w", err)
	}
	f := os.NewFile(uintptr(fd), lockPath)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("chmod instance lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("flock instance lock: %w", err)
	}
	return &InstanceLock{file: f}, nil
}

func chmodSocket(sockPath string) error { return os.Chmod(sockPath, 0o600) }
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe daemon dir %s: %v", dir, err)
	}
	return os.Chmod(dir, 0o700)
}
