package dimahome

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFilterProcessesForTargetsIdentityAndBoundaries(t *testing.T) {
	target := "/tmp/iy-d-123"
	procs := []procEntry{
		{
			PID:     101,
			PPID:    1,
			Command: "/tmp/iy-d-123/rust/dimcode-server app-server --home /tmp/iy-d-123/rust --product-home /tmp/iy-d-123",
		},
		{
			PID:     102,
			PPID:    101,
			Command: "/opt/bin/dim-sharing --home /tmp/iy-d-123/rust serve /tmp/iy-d-123/rust/daemon.sock",
		},
		{
			PID:     103,
			PPID:    500,
			Command: "/usr/bin/tail -f /tmp/iy-d-123/rust/daemon.log",
		},
		{
			PID:     104,
			PPID:    1,
			Command: "/tmp/iy-d-1234/rust/dimcode-server app-server --home /tmp/iy-d-1234/rust --product-home /tmp/iy-d-1234",
		},
		{
			PID:     105,
			PPID:    1,
			Command: "/Users/example/.dimcode-alpha/rust/dimcode-server app-server --home /Users/example/.dimcode-alpha/rust --product-home /Users/example/.dimcode-alpha",
		},
	}

	matched := filterProcessesForTargets(procs, 9999, []string{target})
	if len(matched) != 2 {
		t.Fatalf("expected exactly 2 dima daemon matches, got %d: %+v", len(matched), matched)
	}
	if matched[0].PID != 101 || matched[1].PID != 102 {
		t.Fatalf("unexpected matched PIDs: %+v", matched)
	}
}

func TestExtractDimaDaemonHomeAndDeletedOrphanClassification(t *testing.T) {
	existingDir := t.TempDir()
	spacedDir := filepath.Join(t.TempDir(), "Project Data", ".dimcode-alpha")
	if err := os.MkdirAll(spacedDir, 0o755); err != nil {
		t.Fatalf("mkdir spacedDir: %v", err)
	}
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
			PID:     202,
			PPID:    1,
			Command: spacedDir + "/rust/dimcode-server app-server --home " + spacedDir + "/rust --product-home " + spacedDir + " --web-assets /opt/web",
		},
		{
			PID:  203,
			PPID: 1,
			Argv: []string{
				filepath.Join(spacedDir, "rust", "dimcode-server"),
				"app-server",
				"--home",
				filepath.Join(spacedDir, "rust"),
				"--product-home",
				spacedDir,
			},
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

func TestExtractDimaDaemonHomeNormalizesPaths(t *testing.T) {
	base := filepath.Join(t.TempDir(), "nested", ".dimcode")
	expectedRust := filepath.Join(base, "rust")

	fromCommand, isDaemon := extractDimaDaemonHome(procEntry{
		Command: "/opt/node/bin/dim-sharing --home " + base + "/rust/ serve " + base + "/rust/daemon.sock",
	})
	if !isDaemon || fromCommand != expectedRust {
		t.Fatalf("expected cleaned command home %q, got (%q, %v)", expectedRust, fromCommand, isDaemon)
	}

	fromArgv, isDaemon := extractDimaDaemonHome(procEntry{
		Argv: []string{
			filepath.Join(base, "rust", "dimcode-server"),
			"app-server",
			"--home",
			base + "/rust/.",
		},
	})
	if !isDaemon || fromArgv != expectedRust {
		t.Fatalf("expected cleaned argv home %q, got (%q, %v)", expectedRust, fromArgv, isDaemon)
	}

	emptyHome, isDaemon := extractDimaDaemonHome(procEntry{
		Command: "/opt/node/bin/dim-sharing --version",
	})
	if !isDaemon || emptyHome != "" {
		t.Fatalf("expected empty home without path flags, got (%q, %v)", emptyHome, isDaemon)
	}
}
