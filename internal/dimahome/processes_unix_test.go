//go:build darwin || linux

package dimahome

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsLinuxProcessAliveChecksThreadGroupTasks(t *testing.T) {
	procRoot := t.TempDir()

	writeStat := func(rel, content string) {
		t.Helper()
		full := filepath.Join(procRoot, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}

	writeStat("1001/stat", "1001 (dimcode-server) Z 1 1001 1001 0 -1\n")
	writeStat("1001/task/1001/stat", "1001 (dimcode-server) Z 1 1001 1001 0 -1\n")
	writeStat("1001/task/1002/stat", "1002 (tokio-worker) S 1 1001 1001 0 -1\n")
	if !isLinuxProcessAlive(procRoot, 1001) {
		t.Fatalf("expected process with zombie leader and live worker thread to remain alive")
	}

	writeStat("1003/stat", "1003 (dimcode-server) Z 1 1003 1003 0 -1\n")
	writeStat("1003/task/1003/stat", "1003 (dimcode-server) Z 1 1003 1003 0 -1\n")
	writeStat("1003/task/1004/stat", "1004 (tokio-worker) X 1 1003 1003 0 -1\n")
	if isLinuxProcessAlive(procRoot, 1003) {
		t.Fatalf("expected process with all zombie/dead tasks to be treated as exited")
	}

	writeStat("1005/stat", "1005 (dimcode-server) S 1 1005 1005 0 -1\n")
	if !isLinuxProcessAlive(procRoot, 1005) {
		t.Fatalf("expected sleeping leader process to be alive")
	}

	if isLinuxProcessAlive(procRoot, 1006) {
		t.Fatalf("expected missing proc entry to be exited")
	}
}
