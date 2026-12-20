package hostlock

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
)

const testScopeSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestUnsafePermissionsAndHardlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode and hardlink checks require Unix")
	}
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)

	// Unsafe 0644 lock file must fail with unsafe_host_lock and MUST NOT be silently chmodded.
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lockPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(lockPath, statePath); !IsCode(err, ErrCodeUnsafeHostLock) {
		t.Fatalf("0644 lock Acquire got %v, want unsafe_host_lock", err)
	}
	info, err := os.Lstat(lockPath)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("unsafe lock file mode must not be silently changed, got %o err=%v", info.Mode().Perm(), err)
	}
	if adm := CheckAdmission(lockPath, statePath); adm.Allowed || adm.Reason != ErrCodeUnsafeHostLock {
		t.Fatalf("0644 CheckAdmission got %+v, want unsafe_host_lock", adm)
	}
	_ = os.Remove(lockPath)

	// Hardlink (nlink == 2) lock file rejected.
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hardlink := filepath.Join(dir, "hardlink.lock")
	if err := os.Link(lockPath, hardlink); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(lockPath, statePath); !IsCode(err, ErrCodeUnsafeHostLock) {
		t.Fatalf("hardlink lock Acquire got %v, want unsafe_host_lock", err)
	}
}

func TestSymlinkAndSizeLimitRejection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink checks require Unix")
	}
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)
	target := filepath.Join(dir, "real.file")
	if err := os.WriteFile(target, []byte(`{"schema_version":1,"dirty":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, lockPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(lockPath, statePath); !IsCode(err, ErrCodeUnsafeHostLock) {
		t.Fatalf("symlink lock Acquire got %v, want unsafe_host_lock", err)
	}
	_ = os.Remove(lockPath)

	if err := os.Symlink(target, statePath); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadStateFile(statePath); !IsCode(err, ErrCodeUnsafeHostState) {
		t.Fatalf("symlink state ReadStateFile got %v, want unsafe_host_state", err)
	}
	if adm := CheckAdmission(lockPath, statePath); adm.Allowed || adm.Reason != ErrCodeUnsafeHostState {
		t.Fatalf("symlink state CheckAdmission got %+v, want unsafe_host_state", adm)
	}
	_ = os.Remove(statePath)

	symRoot := filepath.Join(dir, "symroot")
	if err := os.Symlink(dir, symRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(filepath.Join(symRoot, LockFileName), filepath.Join(symRoot, StateFileName)); !IsCode(err, ErrCodeUnsafeHostRoot) {
		t.Fatalf("symlink root Acquire got %v, want unsafe_host_root", err)
	}

	big := make([]byte, MaxStateBytes+10)
	for i := range big {
		big[i] = ' '
	}
	if err := os.WriteFile(statePath, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadStateFile(statePath); !IsCode(err, ErrCodeStateSizeLimit) {
		t.Fatalf("oversized state ReadStateFile got %v, want host_state_size_limit", err)
	}
}

func TestLifecycleMarkDirtyCleanAndAdmit(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)

	lock, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if st := lock.State(); st.SchemaVersion != 1 || st.Dirty {
		t.Fatalf("unexpected initial state: %+v", st)
	}

	// AdmitLocalService while clean persists immediately with empty workers list.
	if err := lock.AdmitLocalService(testScopeSHA, ServiceProcess{PID: 5001, StartTicks: 6001}); err != nil {
		t.Fatalf("AdmitLocalService clean: %v", err)
	}
	persisted, err := ReadStateFile(statePath)
	if err != nil || persisted.LocalService == nil || persisted.LocalService.Service.PID != 5001 {
		t.Fatalf("expected persisted local_service, got (%+v, %v)", persisted, err)
	}

	tok, err := lock.MarkDirty("run-1", "http://127.0.0.1:8080", 5001, 6001, "req-1", "")
	if err != nil || len(tok) != 32 {
		t.Fatalf("MarkDirty got (%q, %v)", tok, err)
	}
	if st := lock.State(); !st.Dirty || st.Kind != "run" || st.DirtyToken != tok {
		t.Fatalf("unexpected dirty state: %+v", st)
	}

	if err := lock.MarkClean(); err != nil {
		t.Fatalf("MarkClean: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("Release must not unlink lock file: %v", err)
	}
	if err := lock.MarkClean(); !IsCode(err, ErrCodeLockNotHeld) {
		t.Fatalf("MarkClean after Release got %v, want host_lock_not_held", err)
	}

	adm := CheckAdmission(lockPath, statePath)
	if !adm.Allowed || adm.Dirty || adm.DirtyToken != tok || adm.RunID != "run-1" || adm.Reason != "clean" {
		t.Fatalf("CheckAdmission after MarkClean = %+v", adm)
	}
}

func TestVerifyManualRecoveryChecks(t *testing.T) {
	dir := t.TempDir()
	lock, err := Acquire(filepath.Join(dir, LockFileName), filepath.Join(dir, StateFileName))
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer func() { _ = lock.Release() }()

	svc := ServiceProcess{
		PID: 5001, StartTicks: 6001,
		Workers: []WorkerProcess{{PID: 5002, StartTicks: 6002}},
	}
	if err := lock.AdmitLocalService(testScopeSHA, svc); err != nil {
		t.Fatalf("AdmitLocalService: %v", err)
	}
	tok, err := lock.MarkDirty("run-rec", "http://127.0.0.1:8080", 5001, 6001, "req-rec", "run")
	if err != nil {
		t.Fatalf("MarkDirty: %v", err)
	}

	aliveSet := map[[2]int64]bool{{5001, 6001}: true, {5002, 6002}: true}
	isAlive := func(pid, ticks int64) (bool, error) { return aliveSet[[2]int64{pid, ticks}], nil }

	if err := lock.VerifyManualRecovery("wrong", "note", 7001, 8001, isAlive); !IsCode(err, ErrCodeInvalidRecovery) {
		t.Fatalf("wrong token got %v", err)
	}
	if err := lock.VerifyManualRecovery(tok, "   ", 7001, 8001, isAlive); !IsCode(err, ErrCodeInvalidRecovery) {
		t.Fatalf("blank note got %v", err)
	}
	if err := lock.VerifyManualRecovery(tok, "restarted", 7001, 8001, isAlive); !IsCode(err, ErrCodeOldServiceAlive) {
		t.Fatalf("alive server got %v", err)
	}
	delete(aliveSet, [2]int64{5001, 6001})
	if err := lock.VerifyManualRecovery(tok, "restarted", 7001, 8001, isAlive); !IsCode(err, ErrCodePreviousLocalAlive) {
		t.Fatalf("alive worker got %v", err)
	}
	delete(aliveSet, [2]int64{5002, 6002})
	if err := lock.VerifyManualRecovery(tok, "restarted", 5001, 6001, isAlive); !IsCode(err, ErrCodeRecoveryNeedsNewProc) {
		t.Fatalf("same process got %v", err)
	}
	if err := lock.VerifyManualRecovery(tok, "restarted", 7001, 8001, isAlive); err != nil {
		t.Fatalf("valid recovery failed: %v", err)
	}
}

func TestPostLockIdentityChangedRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unlink-while-open identity swap test requires Unix")
	}
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)

	lock, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer func() { _ = lock.Release() }()

	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := lock.MarkDirty("r1", "http://127.0.0.1:8080", 10, 20, "q1", "run"); !IsCode(err, ErrCodeIdentityChanged) {
		t.Fatalf("expected host_state_identity_changed after inode swap, got %v", err)
	}
}

func TestConcurrentLockMethodsAndReleaseNoRace(t *testing.T) {
	dir := t.TempDir()
	lock, err := Acquire(filepath.Join(dir, LockFileName), filepath.Join(dir, StateFileName))
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	dead := func(int64, int64) (bool, error) { return false, nil }
	svc := ServiceProcess{PID: 4001, StartTicks: 5001}

	var wg sync.WaitGroup
	releaseCh := make(chan struct{})
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_ = lock.State()
				switch (id + j) % 4 {
				case 0:
					_, err := lock.MarkDirty("run-conc", "http://127.0.0.1:8080", 4001, 5001, "req", "run")
					if err != nil && !IsCode(err, ErrCodeLockNotHeld) {
						t.Errorf("MarkDirty unexpected err: %v", err)
					}
				case 1:
					if err := lock.MarkClean(); err != nil && !IsCode(err, ErrCodeLockNotHeld) {
						t.Errorf("MarkClean unexpected err: %v", err)
					}
				case 2:
					if err := lock.AdmitLocalService(testScopeSHA, svc); err != nil && !IsCode(err, ErrCodeLockNotHeld) {
						t.Errorf("AdmitLocalService unexpected err: %v", err)
					}
				case 3:
					err := lock.VerifyManualRecovery("deadbeef", "note", 9001, 9002, dead)
					if err != nil && !IsCode(err, ErrCodeLockNotHeld) && !IsCode(err, ErrCodeInvalidRecovery) {
						t.Errorf("VerifyManualRecovery unexpected err: %v", err)
					}
				}
				if j == 10 && id == 0 {
					close(releaseCh)
				}
			}
		}(i)
	}
	<-releaseCh
	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	wg.Wait()

	// After Release returns, subsequent writes must always fail with ErrCodeLockNotHeld.
	writesBefore := lock.WriteCount()
	if err := lock.Write(State{SchemaVersion: SchemaVersion}); !IsCode(err, ErrCodeLockNotHeld) {
		t.Fatalf("Write after Release got %v, want host_lock_not_held", err)
	}
	if _, err := lock.MarkDirty("after", "http://127.0.0.1:8080", 1, 2, "q", "run"); !IsCode(err, ErrCodeLockNotHeld) {
		t.Fatalf("MarkDirty after Release got %v, want host_lock_not_held", err)
	}
	if err := lock.AdmitLocalService(testScopeSHA, svc); !IsCode(err, ErrCodeLockNotHeld) {
		t.Fatalf("AdmitLocalService after Release got %v, want host_lock_not_held", err)
	}
	if lock.WriteCount() != writesBefore {
		t.Fatalf("WriteCount increased after Release: before=%d after=%d", writesBefore, lock.WriteCount())
	}
}

func TestInitStateNoReplaceCreatesSingleLinkAndNeverOverwrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX nlink check requires Unix")
	}
	dir := t.TempDir()
	statePath := filepath.Join(dir, StateFileName)
	initBytes, err := (State{SchemaVersion: SchemaVersion, Dirty: false}).MarshalCanonical()
	if err != nil {
		t.Fatal(err)
	}
	if err := publishStateBytes(statePath, initBytes, false); err != nil {
		t.Fatalf("publishStateBytes(overwrite=false): %v", err)
	}
	info, err := os.Lstat(statePath)
	if err != nil {
		t.Fatalf("Lstat statePath: %v", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(st.Nlink) != 1 {
		t.Fatalf("expected Nlink==1 after init, got ok=%v stat=%+v", ok, st)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %o", info.Mode().Perm())
	}
	if _, err := ReadStateBytes(statePath); err != nil {
		t.Fatalf("ReadStateBytes after init failed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != StateFileName {
		t.Fatalf("expected no leftover temp files, got %v", entries)
	}

	// Second overwrite=false call must fail without clobbering existing content or leaving temp files.
	dirtyBytes, err := (State{SchemaVersion: SchemaVersion, Dirty: true, DirtyToken: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RunID: "keep", Kind: "run", Endpoint: "http://127.0.0.1:8080", ServerPID: 10, ProcessStartTicks: 20, RequestID: "r1"}).MarshalCanonical()
	if err != nil {
		t.Fatal(err)
	}
	if err := publishStateBytes(statePath, dirtyBytes, false); !IsCode(err, ErrCodeAtomicWriteFailed) {
		t.Fatalf("expected atomic_write_failed on existing state with overwrite=false, got %v", err)
	}
	got, err := ReadStateFile(statePath)
	if err != nil || got.Dirty {
		t.Fatalf("existing state must stay intact and clean, got (%+v, %v)", got, err)
	}
}
