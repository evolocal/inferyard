package dimahome

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCommandMatchesTargetBoundaries(t *testing.T) {
	target := "/tmp/iy-d-123"
	shouldMatch := []string{
		"/tmp/iy-d-123/rust/dimcode-server app-server --product-home /tmp/iy-d-123",
		"dim-sharing --home /tmp/iy-d-123/rust serve /tmp/iy-d-123/rust/daemon.sock",
		"dimcode-server --product-home=/tmp/iy-d-123",
		`dimcode-server --product-home "/tmp/iy-d-123"`,
	}
	for _, cmd := range shouldMatch {
		if !commandMatchesTarget(cmd, target) {
			t.Errorf("expected target %q to match %q", target, cmd)
		}
	}

	shouldNotMatch := []string{
		"/tmp/iy-d-1234/rust/dimcode-server --product-home /tmp/iy-d-1234",
		"/var/tmp/iy-d-123/rust/dimcode-server",
		"dimcode-server --product-home /Users/xd/.dimcode-alpha",
	}
	for _, cmd := range shouldNotMatch {
		if commandMatchesTarget(cmd, target) {
			t.Errorf("expected target %q NOT to match %q", target, cmd)
		}
	}
}

func TestExtractDimaDaemonHomeAndDeletedOrphanClassification(t *testing.T) {
	existingDir := t.TempDir()
	deletedDir := filepath.Join(t.TempDir(), "gone", ".dimcode")

	procs := []procEntry{
		{
			PID:     101,
			PPID:    1,
			Command: deletedDir + "/rust/dimcode-server app-server --unix " + deletedDir + "/rust/daemon.sock --home " + deletedDir + "/rust --product-home " + deletedDir,
		},
		{
			PID:     102,
			PPID:    101,
			Command: "/opt/node/bin/dim-sharing --home " + deletedDir + "/rust serve " + deletedDir + "/rust/daemon.sock",
		},
		{
			PID:     201,
			PPID:    1,
			Command: existingDir + "/rust/dimcode-server app-server --home " + existingDir + "/rust --product-home " + existingDir,
		},
		{
			PID:     301,
			PPID:    1,
			Command: "/usr/bin/sleep 60",
		},
	}

	orphans := classifyDeletedHomeOrphans(procs, 9999, os.Stat)
	if len(orphans) != 2 {
		t.Fatalf("expected 2 deleted-home orphans, got %d: %+v", len(orphans), orphans)
	}
	if orphans[0].PID != 101 || orphans[0].Reason != "deleted-home" || orphans[0].HomePath != deletedDir {
		t.Fatalf("unexpected first orphan: %+v", orphans[0])
	}
	if orphans[1].PID != 102 || orphans[1].Reason != "deleted-home" || orphans[1].HomePath != filepath.Join(deletedDir, "rust") {
		t.Fatalf("unexpected second orphan: %+v", orphans[1])
	}
}

func TestResolveUpdateLockPath(t *testing.T) {
	prefix := t.TempDir()
	lockPath := filepath.Join(prefix, ".dimcode-update.lock")
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatalf("write lock file: %v", err)
	}
	binDir := filepath.Join(prefix, "lib", "node_modules", "dimcode-alpha", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir binDir: %v", err)
	}
	binPath := filepath.Join(binDir, "dimcode")
	if err := os.WriteFile(binPath, []byte("x"), 0o755); err != nil {
		t.Fatalf("write bin: %v", err)
	}
	got, ok := ResolveUpdateLockPath(binPath)
	if !ok {
		t.Fatal("expected ResolveUpdateLockPath to find .dimcode-update.lock")
	}
	wantReal, _ := filepath.EvalSymlinks(lockPath)
	gotReal, _ := filepath.EvalSymlinks(got)
	if gotReal != wantReal {
		t.Fatalf("ResolveUpdateLockPath = %q, want %q", gotReal, wantReal)
	}
}
