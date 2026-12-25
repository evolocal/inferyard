package logging

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// DefaultMaxFileBytes is the default per-file rotation cap (10 MiB).
const DefaultMaxFileBytes int64 = 10 << 20

type rotatingFileWriter struct {
	mu       sync.Mutex
	path     string
	lockPath string
	maxBytes int64
	file     *os.File
	fileInfo os.FileInfo
	size     int64
	closed   bool
}

func newRotatingFileWriter(rawPath string, maxBytes int64) (*rotatingFileWriter, error) {
	clean := filepath.Clean(strings.TrimSpace(rawPath))
	if clean == "" || clean == "." {
		return nil, errors.New("log file path is empty")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxFileBytes
	}
	if err := os.MkdirAll(filepath.Dir(clean), 0o700); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	w := &rotatingFileWriter{
		path:     clean,
		lockPath: clean + ".lock",
		maxBytes: maxBytes,
	}
	lockFile, err := lockLogFile(w.lockPath)
	if err != nil {
		return nil, err
	}
	defer unlockLogFile(lockFile)
	if err := w.openLocked(os.O_CREATE | os.O_WRONLY | os.O_APPEND); err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		_ = w.file.Close()
		w.file = nil
		w.fileInfo = nil
	}
	return w, nil
}

func (w *rotatingFileWriter) openLocked(flags int) error {
	if err := rejectSymlinkPath(w.path); err != nil {
		return err
	}
	f, err := os.OpenFile(w.path, flags, 0o600)
	if err != nil {
		return fmt.Errorf("open log file %s: %w", w.path, err)
	}
	if runtime.GOOS != "windows" {
		_ = f.Chmod(0o600)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat log file %s: %w", w.path, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return fmt.Errorf("log file path %s is not a regular file", w.path)
	}
	if w.file != nil {
		_ = w.file.Close()
	}
	w.file = f
	w.fileInfo = info
	w.size = info.Size()
	return nil
}

func rejectSymlinkPath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink log file path: %s", path)
	}
	return nil
}

func (w *rotatingFileWriter) syncActiveFileLocked() error {
	diskInfo, err := os.Lstat(w.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return w.openLocked(os.O_CREATE | os.O_WRONLY | os.O_APPEND)
		}
		return err
	}
	if diskInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink log file path: %s", w.path)
	}
	if !diskInfo.Mode().IsRegular() {
		return fmt.Errorf("log file path %s is not a regular file", w.path)
	}
	if w.file == nil || w.fileInfo == nil || !os.SameFile(diskInfo, w.fileInfo) {
		return w.openLocked(os.O_CREATE | os.O_WRONLY | os.O_APPEND)
	}
	w.size = diskInfo.Size()
	return nil
}

func (w *rotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	lockFile, err := lockLogFile(w.lockPath)
	if err != nil {
		return 0, err
	}
	defer unlockLogFile(lockFile)

	if err := w.syncActiveFileLocked(); err != nil {
		return 0, err
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	if runtime.GOOS == "windows" {
		_ = w.file.Close()
		w.file = nil
		w.fileInfo = nil
	}
	return n, err
}

func (w *rotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Sync()
		_ = w.file.Close()
		w.file = nil
		w.fileInfo = nil
	}
	backup := w.path + ".1"
	if err := rejectSymlinkPath(backup); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(backup)
	}
	if err := os.Rename(w.path, backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = w.openLocked(os.O_CREATE | os.O_WRONLY | os.O_APPEND)
		return fmt.Errorf("rotate log file %s: %w", w.path, err)
	}
	return w.openLocked(os.O_CREATE | os.O_WRONLY | os.O_TRUNC)
}

func (w *rotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	w.fileInfo = nil
	return err
}

// fanoutWriter writes to all configured sinks so an unattached/closed stderr
// never prevents durable writes to the rotating log file.
type fanoutWriter struct {
	mu      sync.Mutex
	writers []io.Writer
}

func newFanoutWriter(writers ...io.Writer) io.Writer {
	var valid []io.Writer
	for _, w := range writers {
		if w != nil {
			valid = append(valid, w)
		}
	}
	if len(valid) == 1 {
		return valid[0]
	}
	return &fanoutWriter{writers: valid}
}

func (f *fanoutWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var firstErr error
	succeeded := false
	for _, w := range f.writers {
		if _, err := w.Write(p); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			succeeded = true
		}
	}
	if succeeded {
		return len(p), nil
	}
	if firstErr != nil {
		return 0, firstErr
	}
	return len(p), nil
}
