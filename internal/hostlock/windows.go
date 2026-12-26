//go:build windows

package hostlock

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const (
	winShareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	winNoFollow = windows.FILE_FLAG_OPEN_REPARSE_POINT | windows.FILE_FLAG_BACKUP_SEMANTICS
)

type fileIdentity struct{ volume, indexHigh, indexLow uint32 }

type osLockHandle struct {
	path    string
	handle  windows.Handle
	savedID fileIdentity
	rootID  fileIdentity
}

var errReparsePoint = errors.New("reparse_point_rejected")

func windowsLongPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if strings.HasPrefix(abs, `\\?\`) {
		return abs
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}

func identityFromWinInfo(info windows.ByHandleFileInformation) fileIdentity {
	return fileIdentity{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}
}

func isSafeWinInfo(h windows.Handle, info windows.ByHandleFileInformation) bool {
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 || info.NumberOfLinks != 1 {
		return false
	}
	ft, err := windows.GetFileType(h)
	return err == nil && ft == windows.FILE_TYPE_DISK
}

func openNoFollowWin(path string, access, disposition uint32) (windows.Handle, windows.ByHandleFileInformation, error) {
	var zero windows.ByHandleFileInformation
	ptr, err := windows.UTF16PtrFromString(windowsLongPath(path))
	if err != nil {
		return windows.InvalidHandle, zero, err
	}
	h, err := windows.CreateFile(ptr, access, winShareAll, nil, disposition, winNoFollow, 0)
	if err != nil {
		return windows.InvalidHandle, zero, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return windows.InvalidHandle, zero, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(h)
		return windows.InvalidHandle, zero, errReparsePoint
	}
	return h, info, nil
}

func rootIdentity(dir string) (fileIdentity, error) {
	h, info, err := openNoFollowWin(dir, 0, windows.OPEN_EXISTING)
	if err != nil {
		if errors.Is(err, errReparsePoint) {
			return fileIdentity{}, newError(ErrCodeUnsafeHostRoot, "host lock root is a reparse point", err)
		}
		return fileIdentity{}, newError(ErrCodeLockUnavailable, "host lock root unavailable", err)
	}
	_ = windows.CloseHandle(h)
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fileIdentity{}, newError(ErrCodeUnsafeHostRoot, "host lock root is not a directory", nil)
	}
	return identityFromWinInfo(info), nil
}

func acquireLockHandle(path string) (*osLockHandle, error) {
	rootID, err := rootIdentity(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	const rw = windows.GENERIC_READ | windows.GENERIC_WRITE
	h, info, err := openNoFollowWin(path, rw, windows.CREATE_NEW)
	if errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		h, info, err = openNoFollowWin(path, rw, windows.OPEN_EXISTING)
	}
	if err != nil {
		if errors.Is(err, errReparsePoint) {
			return nil, newError(ErrCodeUnsafeHostLock, "host lock path is a reparse point", err)
		}
		return nil, newError(ErrCodeLockUnavailable, "open host lock failed", err)
	}
	if !isSafeWinInfo(h, info) {
		_ = windows.CloseHandle(h)
		return nil, newError(ErrCodeUnsafeHostLock, "host lock file failed safety checks", nil)
	}
	savedID := identityFromWinInfo(info)
	gate := hostLockGates.acquire(savedID)
	gate.mu.Lock()
	err = lockRangeZeroWin(h)
	gate.mu.Unlock()
	hostLockGates.release(savedID, gate)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	lh := &osLockHandle{path: path, handle: h, savedID: savedID, rootID: rootID}
	if err := lh.checkIdentity(); err != nil {
		_ = lh.release()
		return nil, err
	}
	return lh, nil
}

func lockRangeZeroWithFlagsWin(h windows.Handle, flags uint32) error {
	var ov windows.Overlapped
	err := windows.LockFileEx(h, flags, 0, 1, 0, &ov)
	if err == nil {
		return nil
	}
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return newError(ErrCodeLockHeld, "host lock is held by another process", err)
	}
	return newError(ErrCodeLockUnavailable, "LockFileEx failed", err)
}

func lockRangeZeroSharedWin(h windows.Handle) error {
	return lockRangeZeroWithFlagsWin(h, windows.LOCKFILE_FAIL_IMMEDIATELY)
}

func lockRangeZeroWin(h windows.Handle) error {
	deadline := time.Now().Add(transientProbeRetryWindow)
	backoff := 50 * time.Microsecond
	for attempt := 0; ; attempt++ {
		err := lockRangeZeroWithFlagsWin(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY)
		if err == nil || !IsCode(err, ErrCodeLockHeld) {
			return err
		}
		// If a shared lock also contends, a real exclusive holder is active: fail fast.
		if shErr := lockRangeZeroSharedWin(h); shErr != nil {
			if IsCode(shErr, ErrCodeLockHeld) {
				return err
			}
			return shErr
		}
		var ov windows.Overlapped
		_ = windows.UnlockFileEx(h, 0, 1, 0, &ov)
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
	if h == nil || h.handle == windows.InvalidHandle || h.handle == 0 {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	var finfo windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h.handle, &finfo); err != nil {
		return newError(ErrCodeIdentityChanged, "GetFileInformationByHandle failed", err)
	}
	lh, linfo, err := openNoFollowWin(h.path, 0, windows.OPEN_EXISTING)
	if err != nil {
		return newError(ErrCodeIdentityChanged, "lstat lock path failed", err)
	}
	safeL := isSafeWinInfo(lh, linfo)
	_ = windows.CloseHandle(lh)
	rootNow, err := rootIdentity(filepath.Dir(h.path))
	if err != nil || identityFromWinInfo(finfo) != h.savedID || identityFromWinInfo(linfo) != h.savedID || !safeL || rootNow != h.rootID {
		return newError(ErrCodeIdentityChanged, "host lock identity changed", err)
	}
	return nil
}

func (h *osLockHandle) release() error {
	if h == nil || h.handle == windows.InvalidHandle || h.handle == 0 {
		return nil
	}
	handle := h.handle
	h.handle = windows.InvalidHandle
	var ov windows.Overlapped
	unlockErr := windows.UnlockFileEx(handle, 0, 1, 0, &ov)
	closeErr := windows.CloseHandle(handle)
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}

func probeLockFile(path string) (bool, error) {
	h, info, err := openNoFollowWin(path, windows.GENERIC_READ, windows.OPEN_EXISTING)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return false, nil
		}
		if errors.Is(err, errReparsePoint) {
			return false, newError(ErrCodeUnsafeHostLock, "host lock path is a reparse point", err)
		}
		return false, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if _, err := rootIdentity(filepath.Dir(path)); err != nil {
		return false, err
	}
	if !isSafeWinInfo(h, info) {
		return false, newError(ErrCodeUnsafeHostLock, "host lock file failed safety checks", nil)
	}
	id := identityFromWinInfo(info)
	gate := hostLockGates.acquire(id)
	gate.mu.RLock()
	defer func() {
		gate.mu.RUnlock()
		hostLockGates.release(id, gate)
	}()
	if err := lockRangeZeroSharedWin(h); err != nil {
		if IsCode(err, ErrCodeLockHeld) {
			return true, nil
		}
		return false, err
	}
	var ov windows.Overlapped
	_ = windows.UnlockFileEx(h, 0, 1, 0, &ov)
	return false, nil
}

// ReadStateBytes performs a bounded (1 MiB), no-follow, safety-checked read of statePath.
func ReadStateBytes(path string) ([]byte, error) {
	h, before, err := openNoFollowWin(path, windows.GENERIC_READ, windows.OPEN_EXISTING)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, nil
		}
		if errors.Is(err, errReparsePoint) {
			return nil, newError(ErrCodeUnsafeHostState, "host state path is a reparse point", err)
		}
		return nil, newError(ErrCodeStateUnreadable, "open host state failed", err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if !isSafeWinInfo(h, before) {
		return nil, newError(ErrCodeUnsafeHostState, "host state file failed safety checks", nil)
	}
	var raw []byte
	buf := make([]byte, 32*1024)
	for len(raw) < MaxStateBytes+1 {
		want := min(len(buf), MaxStateBytes+1-len(raw))
		var done uint32
		if err := windows.ReadFile(h, buf[:want], &done, nil); err != nil {
			return nil, newError(ErrCodeStateUnreadable, "read host state failed", err)
		}
		if done == 0 {
			break
		}
		raw = append(raw, buf[:done]...)
	}
	var after windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &after); err != nil {
		return nil, newError(ErrCodeStateUnreadable, "post-read file info failed", err)
	}
	if len(raw) > MaxStateBytes {
		return nil, newError(ErrCodeStateSizeLimit, "host state exceeds 1 MiB limit", nil)
	}
	lh, linfo, err := openNoFollowWin(path, 0, windows.OPEN_EXISTING)
	if err != nil {
		return nil, newError(ErrCodeStateChangedDuringRead, "lstat host state failed after read", err)
	}
	_ = windows.CloseHandle(lh)
	if identityFromWinInfo(before) != identityFromWinInfo(after) || identityFromWinInfo(after) != identityFromWinInfo(linfo) ||
		before.FileSizeHigh != after.FileSizeHigh || before.FileSizeLow != after.FileSizeLow || before.LastWriteTime != after.LastWriteTime {
		return nil, newError(ErrCodeStateChangedDuringRead, "host state changed during read", nil)
	}
	return raw, nil
}

func publishStateBytes(path string, content []byte, overwrite bool) error {
	tmpPath := filepath.Join(filepath.Dir(path), "."+newUUIDHex()+".tmp")
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	h, _, err := openNoFollowWin(tmpPath, windows.GENERIC_WRITE, windows.CREATE_NEW)
	if err != nil {
		return newError(ErrCodeAtomicWriteFailed, "write temporary host state failed", err)
	}
	for len(content) > 0 && err == nil {
		var written uint32
		err = windows.WriteFile(h, content, &written, nil)
		content = content[written:]
	}
	if err == nil {
		err = windows.FlushFileBuffers(h)
	}
	if cErr := windows.CloseHandle(h); err == nil {
		err = cErr
	}
	if err != nil {
		return newError(ErrCodeAtomicWriteFailed, "write temporary host state failed", err)
	}
	srcPtr, err1 := windows.UTF16PtrFromString(windowsLongPath(tmpPath))
	dstPtr, err2 := windows.UTF16PtrFromString(windowsLongPath(path))
	if err1 != nil || err2 != nil {
		return newError(ErrCodeAtomicWriteFailed, "encode host state path failed", err1)
	}
	flags := uint32(windows.MOVEFILE_WRITE_THROUGH)
	if overwrite {
		flags |= windows.MOVEFILE_REPLACE_EXISTING
	}
	if err := windows.MoveFileEx(srcPtr, dstPtr, flags); err != nil {
		return newError(ErrCodeAtomicWriteFailed, "MoveFileExW host state failed", err)
	}
	cleanup = false
	return nil
}
