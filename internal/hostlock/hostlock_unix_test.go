//go:build !windows

package hostlock

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestInitStateNoReplaceCreatesSingleLinkAndNeverOverwrites(t *testing.T) {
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

func TestSyncDirectoryFailureKeepsStateConsistentAndReturnsToken(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)
	lk, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer func() { _ = lk.Release() }()

	origSync := syncDirectoryFn
	syncDirectoryFn = func(string) error { return errors.New("simulated fsync dir failure") }
	t.Cleanup(func() { syncDirectoryFn = origSync })

	writesBefore := lk.WriteCount()
	tok, err := lk.MarkDirty("run-sync-fail", "http://127.0.0.1:8080", 123, 456, "req-1", "run")
	if !IsCode(err, ErrCodeAtomicWriteFailed) {
		t.Fatalf("MarkDirty err = %v, want atomic_write_failed", err)
	}
	if len(tok) != 32 {
		t.Fatalf("expected minted dirty token on post-rename fsync failure, got %q", tok)
	}
	disk, rErr := ReadStateFile(statePath)
	if rErr != nil || !disk.Dirty || disk.DirtyToken != tok {
		t.Fatalf("disk state = (%+v, %v), want dirty with token %q", disk, rErr, tok)
	}
	mem := lk.State()
	if !mem.Dirty || mem.DirtyToken != tok {
		t.Fatalf("in-memory state = %+v, want dirty with token %q", mem, tok)
	}
	if lk.WriteCount() != writesBefore+1 {
		t.Fatalf("WriteCount = %d, want %d", lk.WriteCount(), writesBefore+1)
	}

	// MarkClean under fsync failure still keeps memory & disk aligned.
	if err := lk.MarkClean(); !IsCode(err, ErrCodeAtomicWriteFailed) {
		t.Fatalf("MarkClean err = %v, want atomic_write_failed", err)
	}
	if lk.State().Dirty {
		t.Fatalf("expected in-memory state clean after post-rename fsync failure, got %+v", lk.State())
	}

	// AdmitLocalService while clean under post-rename fsync failure keeps localService aligned with disk.
	svc := ServiceProcess{PID: 7001, StartTicks: 8001}
	if err := lk.AdmitLocalService(testScopeSHA, svc); !IsCode(err, ErrCodeAtomicWriteFailed) {
		t.Fatalf("AdmitLocalService err = %v, want atomic_write_failed", err)
	}
	disk, rErr = ReadStateFile(statePath)
	if rErr != nil || disk.LocalService == nil || disk.LocalService.Service.PID != 7001 {
		t.Fatalf("disk local_service mismatch: (%+v, %v)", disk, rErr)
	}
	if lk.State().LocalService == nil || lk.State().LocalService.Service.PID != 7001 {
		t.Fatalf("in-memory local_service mismatch: %+v", lk.State())
	}
}

func TestAdmitLocalServiceDoesNotMutateOnWriteFailure(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)
	lk, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer func() { _ = lk.Release() }()

	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lk.AdmitLocalService(testScopeSHA, ServiceProcess{PID: 9101, StartTicks: 9201}); !IsCode(err, ErrCodeIdentityChanged) {
		t.Fatalf("AdmitLocalService err = %v, want host_state_identity_changed", err)
	}
	if lk.localService != nil || lk.State().LocalService != nil {
		t.Fatalf("failed AdmitLocalService must not mutate localService: field=%+v state=%+v", lk.localService, lk.State().LocalService)
	}
}

func TestProbeLockRootChecksFIFOAndENOTDIR(t *testing.T) {
	dir := t.TempDir()

	// Missing parent directory returns (false, nil).
	if held, err := ProbeLock(filepath.Join(dir, "missing", LockFileName)); held || err != nil {
		t.Fatalf("missing dir ProbeLock = (%v, %v), want (false, nil)", held, err)
	}

	// Regular file as parent directory (ENOTDIR) must return error, not (false, nil).
	notDir := filepath.Join(dir, "regular")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if held, err := ProbeLock(filepath.Join(notDir, LockFileName)); held || err == nil {
		t.Fatalf("ENOTDIR ProbeLock = (%v, %v), want (false, err)", held, err)
	}

	// Symlink parent directory rejected before open.
	symDir := filepath.Join(dir, "symdir")
	if err := os.Symlink(dir, symDir); err != nil {
		t.Fatal(err)
	}
	if held, err := ProbeLock(filepath.Join(symDir, LockFileName)); held || !IsCode(err, ErrCodeUnsafeHostRoot) {
		t.Fatalf("symlink dir ProbeLock = (%v, %v), want unsafe_host_root", held, err)
	}

	// FIFO lock path fails immediately with O_NONBLOCK instead of hanging.
	fifoPath := filepath.Join(dir, "fifo.lock")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	if held, err := ProbeLock(fifoPath); held || !IsCode(err, ErrCodeUnsafeHostLock) {
		t.Fatalf("FIFO ProbeLock = (%v, %v), want unsafe_host_lock", held, err)
	}
	if _, err := Acquire(fifoPath, filepath.Join(dir, StateFileName)); !IsCode(err, ErrCodeUnsafeHostLock) {
		t.Fatalf("FIFO Acquire err = %v, want unsafe_host_lock", err)
	}
}
