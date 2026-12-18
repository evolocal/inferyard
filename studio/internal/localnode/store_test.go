package localnode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/store"
)

func TestStoreLowMemoryPragmasAndWALTruncate(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultDBName)

	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = st.Close()
		}
	}()

	for pragma, want := range map[string]int{
		"user_version":       2,
		"wal_autocheckpoint": 0,
		"cache_size":         -1024,
		"temp_store":         1,
		"mmap_size":          0,
		"synchronous":        2,
	} {
		var got int
		if err := st.db.QueryRowContext(ctx, "PRAGMA "+pragma+";").Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", pragma, err)
		}
		if got != want {
			t.Fatalf("PRAGMA %s = %d, want %d", pragma, got, want)
		}
	}

	// Write distinct service rows so WAL crosses 512 KiB and triggers out-of-transaction truncation.
	largeArg := strings.Repeat("a", 32*1024)
	sawWALGrow := false
	sawWALTruncated := false
	for i := range 40 {
		rec := ServiceRecord{
			ServiceID:     fmt.Sprintf("svc-wal-%d", i),
			OwnerClientID: "cli-wal",
			OwnerKind:     ClientKindCLI,
			Cmd:           "/usr/bin/true",
			Args:          []string{largeArg},
			PID:           int64(1000 + i),
			StartTicks:    int64(2000 + i),
			Retention:     RetentionKeepOnExit,
			State:         ServiceStateRunning,
			CreatedAt:     "2026-04-01T00:00:00Z",
			UpdatedAt:     "2026-04-01T00:00:01Z",
		}
		if err := st.UpsertService(ctx, rec); err != nil {
			t.Fatalf("UpsertService %d: %v", i, err)
		}
		if info, statErr := os.Stat(dbPath + "-wal"); statErr == nil {
			if info.Size() > 0 && info.Size() < store.DefaultWALTruncateThresholdBytes {
				sawWALGrow = true
			}
			if sawWALGrow && info.Size() == 0 {
				sawWALTruncated = true
				break
			}
		}
	}
	if !sawWALTruncated {
		var sz int64
		if info, statErr := os.Stat(dbPath + "-wal"); statErr == nil {
			sz = info.Size()
		}
		t.Fatalf("expected WAL to truncate automatically after crossing %d bytes (final wal size=%d)", store.DefaultWALTruncateThresholdBytes, sz)
	}

	// Write one small row so WAL is non-empty, then verify Close() checkpoints & truncates cleanly.
	if err := st.InsertJob(ctx, JobRecord{
		JobID:         "job-close-truncate",
		OwnerClientID: "cli-wal",
		OwnerKind:     ClientKindCLI,
		State:         JobStateQueued,
		CreatedAt:     "2026-04-01T00:00:00Z",
		UpdatedAt:     "2026-04-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("InsertJob: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed = true
	if info, statErr := os.Stat(dbPath + "-wal"); statErr == nil && info.Size() != 0 {
		t.Fatalf("expected WAL truncated to 0 on Close, got %d bytes", info.Size())
	}
}
