//go:build !windows

package hostlock

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// ReadStateBytes performs a bounded (1 MiB), no-follow, safety-checked read of statePath.
// Returns (nil, nil) if the file does not exist.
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
	return readCheckedStateFile(file, path)
}

func readCheckedStateFile(file *os.File, path string) ([]byte, error) {
	before, err := file.Stat()
	if err != nil {
		return nil, newError(ErrCodeStateUnreadable, "fstat host state failed", err)
	}
	if !isSafeFileInfo(before) {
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
	if err := verifyReadStability(before, after, path); err != nil {
		return nil, err
	}
	return raw, nil
}

func verifyReadStability(before, after os.FileInfo, path string) error {
	linfo, err := os.Lstat(path)
	if err != nil {
		return newError(ErrCodeStateChangedDuringRead, "lstat host state failed after read", err)
	}
	bid, okB := identityFromInfo(before)
	aid, okA := identityFromInfo(after)
	lid, okL := identityFromInfo(linfo)
	if !okB || !okA || !okL || bid != aid || aid != lid ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return newError(ErrCodeStateChangedDuringRead, "host state changed during read", nil)
	}
	return nil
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
		cleanup = false
	} else {
		if err := publishNoReplace(tmpPath, path); err != nil {
			return err
		}
		cleanup = false
	}
	if err := syncDirectoryFn(dir); err != nil {
		return &Error{Code: ErrCodeAtomicWriteFailed, Message: "fsync host state directory failed", cause: err, published: true}
	}
	return nil
}

func publishNoReplace(tmpPath, path string) error {
	err := renameNoReplace(tmpPath, path)
	if err == nil {
		return nil
	}
	if !isNoReplaceUnsupported(err) {
		return newError(ErrCodeAtomicWriteFailed, "create host state exclusively failed", err)
	}
	if err := os.Link(tmpPath, path); err != nil {
		return newError(ErrCodeAtomicWriteFailed, "link host state failed", err)
	}
	if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return newError(ErrCodeAtomicWriteFailed, "remove temporary host state hardlink failed", err)
	}
	return nil
}

func isNoReplaceUnsupported(err error) bool {
	return errors.Is(err, errNoReplaceUnsupported) ||
		errors.Is(err, unix.ENOSYS) ||
		errors.Is(err, unix.ENOTSUP) ||
		errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, unix.EINVAL)
}

var errNoReplaceUnsupported = errors.New("atomic rename no-replace unsupported")

func writeTempSynced(tmpPath string, content []byte) error {
	fd, err := unix.Open(tmpPath, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), tmpPath)
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if err := writeAll(file, content); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func writeAll(file *os.File, content []byte) error {
	for len(content) > 0 {
		n, err := file.Write(content)
		if err != nil {
			return err
		}
		content = content[n:]
	}
	return nil
}

var syncDirectoryFn = syncDirectory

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
