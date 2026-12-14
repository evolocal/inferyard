package provisioning

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func withRenameHooks(
	t *testing.T,
	renameFn func(string, string) error,
	lstatFn func(string) (os.FileInfo, error),
	transientFn func(error) bool,
) *[]time.Duration {
	t.Helper()
	origRename, origLstat, origSleep, origTransient := renamePathFn, lstatPathFn, retrySleepFn, isTransientRenameErrFn
	t.Cleanup(func() {
		renamePathFn, lstatPathFn, retrySleepFn, isTransientRenameErrFn = origRename, origLstat, origSleep, origTransient
	})
	var slept []time.Duration
	if renameFn != nil {
		renamePathFn = renameFn
	}
	if lstatFn != nil {
		lstatPathFn = lstatFn
	}
	retrySleepFn = func(d time.Duration) { slept = append(slept, d) }
	if transientFn != nil {
		isTransientRenameErrFn = transientFn
	}
	return &slept
}

func TestPublishStagedDirectoryRetriesTransientWindowsRenameError(t *testing.T) {
	tmp := t.TempDir()
	staged := filepath.Join(tmp, "staged")
	target := filepath.Join(tmp, "final")
	if err := os.MkdirAll(staged, 0o755); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	slept := withRenameHooks(t,
		func(oldPath, newPath string) error {
			attempts++
			if attempts <= 3 {
				return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: os.ErrPermission}
			}
			return os.Rename(oldPath, newPath)
		},
		os.Lstat,
		func(err error) bool { return errors.Is(err, os.ErrPermission) },
	)

	if err := PublishStagedDirectory(staged, target); err != nil {
		t.Fatalf("PublishStagedDirectory failed after transient errors: %v", err)
	}
	if attempts != 4 {
		t.Fatalf("expected 4 rename attempts, got %d", attempts)
	}
	if len(*slept) != 3 {
		t.Fatalf("expected 3 backoff sleeps, got %d (%v)", len(*slept), *slept)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("expected target dir to exist: %v", err)
	}
}

func TestPublishStagedDirectoryShortCircuitsWhenTargetAppears(t *testing.T) {
	tmp := t.TempDir()
	staged := filepath.Join(tmp, "staged")
	target := filepath.Join(tmp, "final")
	if err := os.MkdirAll(staged, 0o755); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	slept := withRenameHooks(t,
		func(oldPath, newPath string) error {
			attempts++
			if err := os.MkdirAll(newPath, 0o755); err != nil {
				return err
			}
			return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: os.ErrPermission}
		},
		os.Lstat,
		func(err error) bool { return errors.Is(err, os.ErrPermission) },
	)

	err := PublishStagedDirectory(staged, target)
	prep, ok := errors.AsType[*PreparationError](err)
	if !ok || prep.Reason != "output_exists" {
		t.Fatalf("expected output_exists when target appears concurrently, got %v", err)
	}
	if attempts != 1 || len(*slept) != 0 {
		t.Fatalf("expected fail-fast without sleeping, attempts=%d slept=%v", attempts, *slept)
	}
}
