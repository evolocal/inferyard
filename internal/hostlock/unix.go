//go:build !windows

package hostlock

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type fileIdentity struct{ dev, ino uint64 }

type osLockHandle struct {
	path    string
	file    *os.File
	savedID fileIdentity
	rootID  fileIdentity
}

var (
	errNoReplaceUnsupported = errors.New("atomic rename no-replace unsupported")
	syncDirectoryFn         = syncDirectory
)

func identityFromInfo(info os.FileInfo) (fileIdentity, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileIdentity{}, false
	}
	return fileIdentity{uint64(st.Dev), uint64(st.Ino)}, true
}

func isSafeFileInfo(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && uint64(st.Nlink) == 1 && int(st.Uid) == os.Getuid() && (uint32(st.Mode)&0o7777) == 0o600
}

func isSharedGroupDir(dir string) (uint32, bool) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (uint32(st.Mode)&0o7777) != 0o770 {
		return 0, false
	}
	gid := int(st.Gid)
	if int(st.Uid) == os.Getuid() || gid == os.Getegid() {
		return st.Gid, true
	}
	if groups, gErr := os.Getgroups(); gErr == nil && slices.Contains(groups, gid) {
		return st.Gid, true
	}
	return 0, false
}

func isSafeFileInfoForDir(dir string, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || uint64(st.Nlink) != 1 {
		return false
	}
	perm := uint32(st.Mode) & 0o7777
	if sharedGid, shared := isSharedGroupDir(dir); shared {
		return st.Gid == sharedGid && (perm == 0o660 || (int(st.Uid) == os.Getuid() && perm == 0o600))
	}
	return int(st.Uid) == os.Getuid() && perm == 0o600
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

func acquireLockHandle(path string) (*osLockHandle, error) {
	dir := filepath.Dir(path)
	rootID, err := rootIdentity(dir)
	if err != nil {
		return nil, err
	}
	sharedGid, shared := isSharedGroupDir(dir)
	filePerm := os.FileMode(0o600)
	if shared {
		filePerm = 0o660
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, uint32(filePerm))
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
		if shared {
			_ = file.Chown(-1, int(sharedGid))
		}
		if err := file.Chmod(filePerm); err != nil {
			_ = file.Close()
			return nil, newError(ErrCodeLockUnavailable, "chmod host lock failed", err)
		}
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, newError(ErrCodeLockUnavailable, "stat host lock failed", err)
	}
	savedID, ok := identityFromInfo(info)
	if !isSafeFileInfoForDir(dir, info) || !ok {
		_ = file.Close()
		return nil, newError(ErrCodeUnsafeHostLock, "host lock file failed safety checks", nil)
	}
	gate := hostLockGates.acquire(savedID)
	gate.mu.Lock()
	err = flockExclusiveNB(file)
	gate.mu.Unlock()
	hostLockGates.release(savedID, gate)
	if err != nil {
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

func flockNB(file *os.File, how int) error {
	for {
		err := unix.Flock(int(file.Fd()), how|unix.LOCK_NB)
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

func flockExclusiveNB(file *os.File) error {
	deadline := time.Now().Add(transientProbeRetryWindow)
	backoff := 50 * time.Microsecond
	for attempt := 0; ; attempt++ {
		err := flockNB(file, unix.LOCK_EX)
		if err == nil || !IsCode(err, ErrCodeLockHeld) {
			return err
		}
		if shErr := flockNB(file, unix.LOCK_SH); shErr != nil {
			if IsCode(shErr, ErrCodeLockHeld) {
				return err
			}
			return shErr
		}
		_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
		if !time.Now().Before(deadline) {
			return err
		}
		if attempt == 0 {
			runtime.Gosched()
			continue
		}
		time.Sleep(backoff)
		backoff = min(backoff*2, transientProbeMaxBackoff)
	}
}

func (h *osLockHandle) checkIdentity() error {
	if h == nil || h.file == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	finfo, err1 := h.file.Stat()
	linfo, err2 := os.Lstat(h.path)
	rootNow, err3 := rootIdentity(filepath.Dir(h.path))
	if err1 != nil || err2 != nil || err3 != nil {
		return newError(ErrCodeIdentityChanged, "host lock identity check failed", err1)
	}
	fid, okF := identityFromInfo(finfo)
	lid, okL := identityFromInfo(linfo)
	if !okF || !okL || fid != h.savedID || lid != h.savedID || !isSafeFileInfoForDir(filepath.Dir(h.path), linfo) || rootNow != h.rootID {
		return newError(ErrCodeIdentityChanged, "host lock identity changed", nil)
	}
	return nil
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
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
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
	id, ok := identityFromInfo(info)
	if !isSafeFileInfoForDir(filepath.Dir(path), info) || !ok {
		return false, newError(ErrCodeUnsafeHostLock, "host lock file failed safety checks", nil)
	}
	gate := hostLockGates.acquire(id)
	gate.mu.RLock()
	defer func() {
		gate.mu.RUnlock()
		hostLockGates.release(id, gate)
	}()
	if err := flockNB(file, unix.LOCK_SH); err != nil {
		if IsCode(err, ErrCodeLockHeld) {
			return true, nil
		}
		return false, err
	}
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	return false, nil
}

func ReadStateBytes(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		if errors.Is(err, unix.ELOOP) {
			return nil, newError(ErrCodeUnsafeHostState, "host state path is a symlink", err)
		}
		return nil, newError(ErrCodeStateUnreadable, "open host state failed", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	before, err := file.Stat()
	if err != nil {
		return nil, newError(ErrCodeStateUnreadable, "fstat host state failed", err)
	}
	if !isSafeFileInfoForDir(filepath.Dir(path), before) {
		return nil, newError(ErrCodeUnsafeHostState, "host state file failed safety checks", nil)
	}
	raw, err := io.ReadAll(io.LimitReader(file, MaxStateBytes+1))
	if err != nil {
		return nil, newError(ErrCodeStateUnreadable, "read host state failed", err)
	}
	after, err := file.Stat()
	if err != nil {
		return nil, newError(ErrCodeStateUnreadable, "post-read fstat host state failed", err)
	}
	if len(raw) > MaxStateBytes {
		return nil, newError(ErrCodeStateSizeLimit, "host state exceeds 1 MiB limit", nil)
	}
	linfo, lErr := os.Lstat(path)
	bid, okB := identityFromInfo(before)
	aid, okA := identityFromInfo(after)
	var lid fileIdentity
	var okL bool
	if lErr == nil {
		lid, okL = identityFromInfo(linfo)
	}
	if lErr != nil || !okB || !okA || !okL || bid != aid || aid != lid || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil, newError(ErrCodeStateChangedDuringRead, "host state changed during read", lErr)
	}
	return raw, nil
}

func publishStateBytes(path string, content []byte, overwrite bool) error {
	dir := filepath.Dir(path)
	tmpPath := filepath.Join(dir, "."+newUUIDHex()+".tmp")
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := writeTempSynced(tmpPath, content); err != nil {
		return newError(ErrCodeAtomicWriteFailed, "write temporary host state failed", err)
	}
	if overwrite {
		if err := os.Rename(tmpPath, path); err != nil {
			return newError(ErrCodeAtomicWriteFailed, "replace host state failed", err)
		}
	} else if err := renameNoReplace(tmpPath, path); err != nil {
		if !errors.Is(err, errNoReplaceUnsupported) && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.EINVAL) {
			return newError(ErrCodeAtomicWriteFailed, "create host state exclusively failed", err)
		}
		if err := os.Link(tmpPath, path); err != nil {
			return newError(ErrCodeAtomicWriteFailed, "link host state failed", err)
		}
		if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return newError(ErrCodeAtomicWriteFailed, "remove temporary host state hardlink failed", err)
		}
	}
	cleanup = false
	if err := syncDirectoryFn(dir); err != nil {
		return &Error{Code: ErrCodeAtomicWriteFailed, Message: "fsync host state directory failed", cause: err, published: true}
	}
	return nil
}

func writeTempSynced(tmpPath string, content []byte) error {
	sharedGid, shared := isSharedGroupDir(filepath.Dir(tmpPath))
	filePerm := os.FileMode(0o600)
	if shared {
		filePerm = 0o660
	}
	fd, err := unix.Open(tmpPath, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(filePerm))
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), tmpPath)
	if shared {
		_ = file.Chown(-1, int(sharedGid))
	}
	err = file.Chmod(filePerm)
	for len(content) > 0 && err == nil {
		var n int
		n, err = file.Write(content)
		content = content[n:]
	}
	if err == nil {
		err = file.Sync()
	}
	if cErr := file.Close(); err == nil {
		err = cErr
	}
	return err
}

func syncDirectory(dir string) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	syncErr := unix.Fsync(fd)
	closeErr := unix.Close(fd)
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
