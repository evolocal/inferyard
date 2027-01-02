//go:build !windows

package community

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func flockRetryEINTR(fd int, how int) error {
	for {
		err := syscall.Flock(fd, how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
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
	if err := flockRetryEINTR(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = flockRetryEINTR(int(f.Fd()), syscall.LOCK_UN) }()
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
	for {
		err := flockRetryEINTR(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			defer func() { _ = flockRetryEINTR(int(f.Fd()), syscall.LOCK_UN) }()
			return fn()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return err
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
