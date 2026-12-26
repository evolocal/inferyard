package matrix

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"

	"inferyard/internal/hostlock"
)

type OutputLock struct {
	lock *hostlock.Lock
}

func resolveLockDir(outDir string) string {
	cleaned := filepath.Clean(outDir)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		return resolved
	}
	return cleaned
}

func outputLockStatePath(lockPath string) (string, error) {
	dir := filepath.Join(os.TempDir(), "inferyard-matrix-locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.Clean(lockPath)))
	return filepath.Join(dir, hex.EncodeToString(sum[:12])+".state.json"), nil
}

func AcquireOutputLock(outDir string, wait time.Duration) (*OutputLock, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(resolveLockDir(outDir), OutputLockFile)
	statePath, err := outputLockStatePath(lockPath)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		l, err := hostlock.Acquire(lockPath, statePath)
		if err == nil {
			return &OutputLock{lock: l}, nil
		}
		if !hostlock.IsCode(err, hostlock.ErrCodeLockHeld) {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, &MatrixBlockedError{Reason: "matrix_already_running"}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (l *OutputLock) Release() error {
	if l == nil || l.lock == nil {
		return nil
	}
	lock := l.lock
	l.lock = nil
	return lock.Release()
}

func OutputRunning(outDir string) bool {
	lockPath := filepath.Join(resolveLockDir(outDir), OutputLockFile)
	info, err := os.Stat(lockPath)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	held, err := hostlock.ProbeLock(lockPath)
	return err == nil && held
}
