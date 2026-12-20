//go:build !windows

package hostlock

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

type fileIdentity struct {
	dev uint64
	ino uint64
}

type osLockHandle struct {
	path    string
	file    *os.File
	savedID fileIdentity
	rootID  fileIdentity
}

func identityFromInfo(info os.FileInfo) (fileIdentity, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileIdentity{}, false
	}
	return fileIdentity{dev: uint64(st.Dev), ino: uint64(st.Ino)}, true
}

func isSafeFileInfo(info os.FileInfo) bool {
	if !info.Mode().IsRegular() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return uint64(st.Nlink) == 1 &&
		int(st.Uid) == os.Getuid() &&
		(uint32(st.Mode)&0o7777) == 0o600
}

func rootIdentity(dir string) (fileIdentity, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return fileIdentity{}, newError(ErrCodeLockUnavailable, "host lock root unavailable", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fileIdentity{}, newError(ErrCodeUnsafeHostRoot, "host lock root is not a real directory", nil)
	}
	id, ok := identityFromInfo(info)
	if !ok {
		return fileIdentity{}, newError(ErrCodeUnsafeHostRoot, "host lock root identity unavailable", nil)
	}
	return id, nil
}

func openLockFileNoFollow(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0o600)
	created := err == nil
	if errors.Is(err, unix.EEXIST) {
		fd, err = unix.Open(path, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	}
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, newError(ErrCodeUnsafeHostLock, "host lock path is a symlink", err)
		}
		return nil, newError(ErrCodeLockUnavailable, "open host lock failed", err)
	}
	file := os.NewFile(uintptr(fd), path)
	if created {
		if err := file.Chmod(0o600); err != nil {
			_ = file.Close()
			return nil, newError(ErrCodeLockUnavailable, "chmod host lock failed", err)
		}
	}
	return file, nil
}

func acquireLockHandle(path string) (*osLockHandle, error) {
	rootID, err := rootIdentity(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	file, err := openLockFileNoFollow(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, newError(ErrCodeLockUnavailable, "stat host lock failed", err)
	}
	if !isSafeFileInfo(info) {
		_ = file.Close()
		return nil, newError(ErrCodeUnsafeHostLock, "host lock file failed safety checks", nil)
	}
	savedID, ok := identityFromInfo(info)
	if !ok {
		_ = file.Close()
		return nil, newError(ErrCodeUnsafeHostLock, "host lock identity unavailable", nil)
	}
	if err := flockExclusiveNB(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	h := &osLockHandle{path: path, file: file, savedID: savedID, rootID: rootID}
	if err := h.checkIdentity(); err != nil {
		_ = h.release()
		return nil, err
	}
	return h, nil
}

func flockExclusiveNB(file *os.File) error {
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return newError(ErrCodeLockHeld, "host lock is held by another process", err)
		}
		return newError(ErrCodeLockUnavailable, "flock host lock failed", err)
	}
}

func (h *osLockHandle) checkIdentity() error {
	if h == nil || h.file == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	finfo, err := h.file.Stat()
	if err != nil {
		return newError(ErrCodeIdentityChanged, "fstat lock handle failed", err)
	}
	linfo, err := os.Lstat(h.path)
	if err != nil {
		return newError(ErrCodeIdentityChanged, "lstat lock path failed", err)
	}
	rootNow, err := rootIdentity(filepath.Dir(h.path))
	if err != nil {
		return newError(ErrCodeIdentityChanged, "lock root identity changed", err)
	}
	if !h.matchesIdentity(finfo, linfo, rootNow) {
		return newError(ErrCodeIdentityChanged, "host lock identity changed", nil)
	}
	return nil
}

func (h *osLockHandle) matchesIdentity(finfo, linfo os.FileInfo, rootNow fileIdentity) bool {
	fid, okF := identityFromInfo(finfo)
	lid, okL := identityFromInfo(linfo)
	return okF && okL && fid == h.savedID && lid == h.savedID && isSafeFileInfo(linfo) && rootNow == h.rootID
}

func (h *osLockHandle) release() error {
	if h == nil || h.file == nil {
		return nil
	}
	file := h.file
	h.file = nil
	unlockErr := unix.Flock(int(file.Fd()), unix.LOCK_UN)
	closeErr := file.Close()
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}

func probeLockFile(path string) (bool, error) {
	if _, err := rootIdentity(filepath.Dir(path)); err != nil {
		if IsCode(err, ErrCodeLockUnavailable) && errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, nil
		}
		if errors.Is(err, unix.ELOOP) {
			return false, newError(ErrCodeUnsafeHostLock, "host lock path is a symlink", err)
		}
		return false, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	if !isSafeFileInfo(info) {
		return false, newError(ErrCodeUnsafeHostLock, "host lock file failed safety checks", nil)
	}
	if err := flockExclusiveNB(file); err != nil {
		if IsCode(err, ErrCodeLockHeld) {
			return true, nil
		}
		return false, err
	}
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	return false, nil
}
