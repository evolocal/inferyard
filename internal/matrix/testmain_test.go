package matrix

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/hostlock"
	"inferyard/internal/localnode"
)

func TestMain(m *testing.M) {
	localnode.SetDefaultForceEphemeral(true)
	var ownedLockDir string
	if strings.TrimSpace(os.Getenv(hostlock.LockDirEnv)) == "" {
		if dir, err := os.MkdirTemp("", "inferyard-matrix-hostlock-*"); err == nil {
			ownedLockDir = dir
			_ = os.Setenv(hostlock.LockDirEnv, dir)
		}
	}
	code := m.Run()
	if ownedLockDir != "" {
		_ = os.RemoveAll(ownedLockDir)
	}
	os.Exit(code)
}

func TestDefaultHostDirtyAndRecoveryFieldsHonorIsolatedHostLockDir(t *testing.T) {
	cleanDir := t.TempDir()
	t.Setenv(hostlock.LockDirEnv, cleanDir)
	if defaultHostDirty("") {
		t.Fatal("expected clean isolated hostlock dir to report not dirty")
	}

	dirtyDir := t.TempDir()
	t.Setenv(hostlock.LockDirEnv, dirtyDir)
	rawDirty := []byte(`{"schema_version":1,"dirty":true,"run_id":"isolated-probe","pid":999999,"phase":"benchmark"}`)
	if err := os.WriteFile(filepath.Join(dirtyDir, hostlock.StateFileName), rawDirty, 0o600); err != nil {
		t.Fatal(err)
	}
	if !defaultHostDirty("") {
		t.Fatal("expected dirty isolated hostlock dir without token to report host dirty")
	}

	recDir := t.TempDir()
	t.Setenv(hostlock.LockDirEnv, recDir)
	hl, err := hostlock.Acquire(filepath.Join(recDir, hostlock.LockFileName), filepath.Join(recDir, hostlock.StateFileName))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := hl.MarkDirty("isolated-rec", "http://127.0.0.1:48857", 999999, 12345, "req-1", "run")
	if err != nil {
		_ = hl.Release()
		t.Fatal(err)
	}
	_ = hl.Release()
	if gotTok, gotNote := RecoveryFields("", nil, func(int) (int64, error) { return 0, os.ErrNotExist }); gotTok != tok || gotNote != dirtyRecoveryNote {
		t.Fatalf("RecoveryFields default path: got (%q, %q), want (%q, %q)", gotTok, gotNote, tok, dirtyRecoveryNote)
	}
}
