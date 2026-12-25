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
	maxBytes int64
	file     *os.File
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
	if err := rejectSymlinkPath(clean); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(clean, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open log file %s: %w", clean, err)
	}
	if runtime.GOOS != "windows" {
		_ = f.Chmod(0o600)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat log file %s: %w", clean, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("log file path %s is not a regular file", clean)
	}
	return &rotatingFileWriter{
		path:     clean,
		maxBytes: maxBytes,
		file:     f,
		size:     info.Size(),
	}, nil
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

func (w *rotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.file == nil {
		return 0, os.ErrClosed
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Sync()
		_ = w.file.Close()
		w.file = nil
	}
	backup := w.path + ".1"
	if err := rejectSymlinkPath(backup); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(backup)
	}
	if err := os.Rename(w.path, backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Reopen current file so subsequent writes aren't permanently broken.
		if f, oErr := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); oErr == nil {
			w.file = f
		}
		return fmt.Errorf("rotate log file %s: %w", w.path, err)
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("reopen rotated log file %s: %w", w.path, err)
	}
	if runtime.GOOS != "windows" {
		_ = f.Chmod(0o600)
	}
	w.file = f
	w.size = 0
	return nil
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
