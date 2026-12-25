//go:build !windows

package logging

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func lockLogFile(path string) (*os.File, error) {
	if err := rejectSymlinkPath(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open log lock %s: %w", path, err)
	}
	_ = f.Chmod(0o600)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("stat log lock %s: %w", path, err)
		}
		return nil, fmt.Errorf("log lock path %s is not a regular file", path)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("flock log lock %s: %w", path, err)
	}
	return f, nil
}

func unlockLogFile(f *os.File) {
	if f == nil {
		return
	}
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
	_ = f.Close()
}
