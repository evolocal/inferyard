package hostlock

import (
	"path/filepath"
	"testing"
)

func TestResolveDefaultPathsHonorLockDirEnv(t *testing.T) {
	customDir := filepath.Join(t.TempDir(), "isolated-lock")
	t.Setenv(LockDirEnv, "  "+customDir+"  ")
	gotDir, err := ResolveDefaultDir()
	if err != nil {
		t.Fatalf("ResolveDefaultDir: %v", err)
	}
	if gotDir != filepath.Clean(customDir) {
		t.Fatalf("ResolveDefaultDir() = %q, want %q", gotDir, filepath.Clean(customDir))
	}
	gotLock, err := ResolveDefaultLockPath()
	if err != nil || gotLock != filepath.Join(filepath.Clean(customDir), LockFileName) {
		t.Fatalf("ResolveDefaultLockPath() = (%q, %v), want %q", gotLock, err, filepath.Join(filepath.Clean(customDir), LockFileName))
	}
	gotState, err := ResolveDefaultStatePath()
	if err != nil || gotState != filepath.Join(filepath.Clean(customDir), StateFileName) {
		t.Fatalf("ResolveDefaultStatePath() = (%q, %v), want %q", gotState, err, filepath.Join(filepath.Clean(customDir), StateFileName))
	}
	t.Setenv(LockDirEnv, "   ")
	wantPlatform, err := resolvePlatformDefaultDir()
	if err != nil {
		t.Fatalf("resolvePlatformDefaultDir: %v", err)
	}
	if fallback, err := ResolveDefaultDir(); err != nil || fallback != wantPlatform {
		t.Fatalf("ResolveDefaultDir() whitespace fallback = (%q, %v), want %q", fallback, err, wantPlatform)
	}
}
