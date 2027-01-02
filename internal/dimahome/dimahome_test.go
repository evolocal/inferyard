package dimahome

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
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

func TestExtractDimaDaemonHomeSeparatorsAndEmptyHome(t *testing.T) {
	base := filepath.Join(t.TempDir(), "nested", ".dimcode")
	expectedRust := filepath.Join(base, "rust")

	fromCommand, isDaemon := extractDimaDaemonHome(procEntry{
		Command: "/opt/node/bin/dim-sharing --home " + base + "/rust serve " + base + "/rust/daemon.sock",
	})
	if !isDaemon || fromCommand != expectedRust {
		t.Fatalf("expected native command home %q, got (%q, %v)", expectedRust, fromCommand, isDaemon)
	}

	fromArgv, isDaemon := extractDimaDaemonHome(procEntry{
		Argv: []string{
			filepath.Join(base, "rust", "dimcode-server"),
			"app-server",
			"--home",
			base + "/rust",
		},
	})
	if !isDaemon || fromArgv != expectedRust {
		t.Fatalf("expected native argv home %q, got (%q, %v)", expectedRust, fromArgv, isDaemon)
	}

	emptyHome, isDaemon := extractDimaDaemonHome(procEntry{
		Command: "/opt/node/bin/dim-sharing --version",
	})
	if !isDaemon || emptyHome != "" {
		t.Fatalf("expected empty home without path flags, got (%q, %v)", emptyHome, isDaemon)
	}
}

func TestClassifyDeletedHomeOrphansPreservesSymlinkDotDotResolution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows normalizes .. lexically before symlink traversal")
	}
	root := t.TempDir()
	realProject := filepath.Join(root, "data", "project")
	realHome := filepath.Join(root, "data", ".dimcode")
	if err := os.MkdirAll(realProject, 0o755); err != nil {
		t.Fatalf("mkdir realProject: %v", err)
	}
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatalf("mkdir realHome: %v", err)
	}
	symlink := filepath.Join(root, "current")
	if err := os.Symlink(realProject, symlink); err != nil {
		t.Skipf("symlink creation unavailable on this host: %v", err)
	}

	existingViaSymlink := symlink + string(filepath.Separator) + ".." + string(filepath.Separator) + ".dimcode"
	missingViaSymlink := symlink + string(filepath.Separator) + ".." + string(filepath.Separator) + ".dimcode-missing"
	if _, err := os.Stat(existingViaSymlink); err != nil {
		t.Fatalf("expected symlink parent home to exist: %v", err)
	}

	procs := []procEntry{
		{
			PID:     401,
			PPID:    1,
			Command: "/opt/bin/dimcode-server app-server --product-home " + existingViaSymlink,
		},
		{
			PID:  402,
			PPID: 1,
			Argv: []string{
				"/opt/bin/dimcode-server",
				"app-server",
				"--product-home",
				missingViaSymlink,
			},
		},
	}

	orphans := classifyDeletedHomeOrphans(procs, 9999, os.Stat)
	if len(orphans) != 1 {
		t.Fatalf("expected only missing symlink-parent home to be orphan, got %d: %+v", len(orphans), orphans)
	}
	if orphans[0].PID != 402 || orphans[0].HomePath != missingViaSymlink {
		t.Fatalf("unexpected orphan: %+v", orphans[0])
	}
}

func TestCloseTracksPreStopPIDWhenDaemonStopClearsCmdline(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "isolated-dima")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatalf("mkdir homeDir: %v", err)
	}
	h := &Handle{Dir: homeDir, canonicalDir: homeDir}

	stopRan := false
	alivePolls := 0
	termCalls := 0
	killCalls := 0

	deps := closeDeps{
		runStop: func(_ context.Context, _, _ string, _ []string) error {
			stopRan = true
			return nil
		},
		findProcesses: func(_ []string) ([]procEntry, error) {
			if !stopRan {
				return []procEntry{{PID: 4242, PPID: 1, Command: homeDir + "/rust/dimcode-server --product-home " + homeDir}}, nil
			}
			return nil, nil
		},
		signalTerm: func(_ int) error {
			termCalls++
			return nil
		},
		signalKill: func(_ int) error {
			killCalls++
			return nil
		},
		isPIDAlive: func(pid int) bool {
			if pid != 4242 {
				return false
			}
			alivePolls++
			return alivePolls < 3
		},
	}

	if err := h.closeWithDeps("fake-dima", nil, CloseOptions{TermGrace: time.Second, KillGrace: time.Second}, deps); err != nil {
		t.Fatalf("closeWithDeps failed: %v", err)
	}
	if alivePolls < 3 {
		t.Fatalf("expected closeWithDeps to wait until pre-stop PID worker threads exited after daemon stop cleared cmdline, got alivePolls=%d", alivePolls)
	}
	if termCalls != 0 || killCalls != 0 {
		t.Fatalf("expected graceful wait without spurious signals while daemon stop exited, got term=%d kill=%d", termCalls, killCalls)
	}
}

func TestCloseNeverKillsUnconfirmedRecycledPreStopPID(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "isolated-dima-recycled")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatalf("mkdir homeDir: %v", err)
	}
	h := &Handle{Dir: homeDir, canonicalDir: homeDir}
	recycled := procEntry{PID: 4242, PPID: 1, Argv: []string{"dimcode-server", "--product-home", homeDir}}
	termCalls := 0
	killCalls := 0

	deps := closeDeps{
		runStop: func(_ context.Context, _, _ string, _ []string) error {
			recycled.Argv = []string{"unrelated-editor"}
			return nil
		},
		findProcesses: func(targets []string) ([]procEntry, error) {
			return filterProcessesForTargets([]procEntry{recycled}, os.Getpid(), targets), nil
		},
		signalTerm: func(_ int) error {
			termCalls++
			return nil
		},
		signalKill: func(_ int) error {
			killCalls++
			return nil
		},
		isPIDAlive: func(pid int) bool {
			return pid == 4242
		},
	}

	if err := h.closeWithDeps("fake-dima", nil, CloseOptions{TermGrace: 50 * time.Millisecond, KillGrace: 50 * time.Millisecond}, deps); err != nil {
		t.Fatalf("closeWithDeps failed on recycled PID: %v", err)
	}
	if termCalls != 0 || killCalls != 0 {
		t.Fatalf("must never signal unconfirmed recycled pre-stop PID, got term=%d kill=%d", termCalls, killCalls)
	}
}
