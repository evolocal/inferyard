package localnode

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestHostLockBooleanPrecheck(t *testing.T) {
	stateDir := shortTempDir(t)
	lockDir := shortTempDir(t)
	lockPath := filepath.Join(lockDir, hostLockFileName)
	statePath := filepath.Join(lockDir, hostStateFileName)

	d, err := Start(Config{
		StateDir:    stateDir,
		HostLockDir: lockDir,
	})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()
	ctx := context.Background()
	c := mustDial(t, d.SocketPath())

	// 1. Clean state file retaining lingering dirty_token (exact HostLock.clean() state) -> ALLOWED.
	cleanPayload := `{"schema_version":1,"dirty":false,"dirty_token":"prior-token-123","run_id":"run-prev","kind":"run","endpoint":"http://127.0.0.1:8080","server_pid":4242,"process_start_ticks":9001,"request_id":"req-prev"}`
	if err := os.WriteFile(statePath, []byte(cleanPayload), 0o600); err != nil {
		t.Fatalf("write clean state: %v", err)
	}
	res, err := c.CheckHostLock(ctx)
	if err != nil || !res.Allowed || res.Dirty || res.DirtyToken != "prior-token-123" {
		t.Fatalf("expected clean state with lingering dirty_token to be ALLOWED, got %+v err=%v", res, err)
	}

	// 2. Boolean dirty == true -> BLOCKED (host_state_dirty).
	dirtyPayload := `{"schema_version":1,"dirty":true,"dirty_token":"active-token","run_id":"run-crash","kind":"run","endpoint":"http://127.0.0.1:8080","server_pid":4242,"process_start_ticks":9001,"request_id":"req-crash"}`
	if err := os.WriteFile(statePath, []byte(dirtyPayload), 0o600); err != nil {
		t.Fatalf("write dirty state: %v", err)
	}
	res, err = c.CheckHostLock(ctx)
	if err != nil || res.Allowed || !res.Dirty || res.Reason != "host_state_dirty" {
		t.Fatalf("expected dirty=true to be BLOCKED (host_state_dirty), got %+v err=%v", res, err)
	}

	// 3. Held external lock even when state is clean -> BLOCKED (host_lock_held).
	if err := os.WriteFile(statePath, []byte(cleanPayload), 0o600); err != nil {
		t.Fatalf("restore clean state: %v", err)
	}
	extLock, err := AcquireExclusiveLock(lockPath)
	if err != nil {
		t.Fatalf("acquire external host lock: %v", err)
	}
	res, err = c.CheckHostLock(ctx)
	if err != nil || res.Allowed || res.Reason != "host_lock_held" {
		_ = extLock.Close()
		t.Fatalf("expected held external lock to be BLOCKED (host_lock_held), got %+v err=%v", res, err)
	}
	if err := extLock.Close(); err != nil {
		t.Fatalf("release external host lock: %v", err)
	}
	res, err = c.CheckHostLock(ctx)
	if err != nil || !res.Allowed {
		t.Fatalf("expected admission ALLOWED after lock release, got %+v err=%v", res, err)
	}

	// 4. Missing dirty boolean or malformed JSON -> fail-closed BLOCKED.
	for name, raw := range map[string]string{
		"missing_dirty":   `{"schema_version":1,"dirty_token":"orphan"}`,
		"non_bool_dirty":  `{"schema_version":1,"dirty":"false"}`,
		"malformed_json":  `{"schema_version":1,`,
		"invalid_version": `{"schema_version":2,"dirty":false}`,
	} {
		if err := os.WriteFile(statePath, []byte(raw), 0o600); err != nil {
			t.Fatalf("write %s state: %v", name, err)
		}
		res, err = c.CheckHostLock(ctx)
		if err != nil || res.Allowed {
			t.Fatalf("%s: expected fail-closed BLOCKED, got %+v err=%v", name, res, err)
		}
	}
}
