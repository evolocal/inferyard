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

	if err := lk.MarkClean(); !IsCode(err, ErrCodeAtomicWriteFailed) {
		t.Fatalf("MarkClean err = %v, want atomic_write_failed", err)
	}
	if lk.State().Dirty {
		t.Fatalf("expected in-memory state clean after post-rename fsync failure, got %+v", lk.State())
	}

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

	if held, err := ProbeLock(filepath.Join(dir, "missing", LockFileName)); held || err != nil {
		t.Fatalf("missing dir ProbeLock = (%v, %v), want (false, nil)", held, err)
	}

	notDir := filepath.Join(dir, "regular")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if held, err := ProbeLock(filepath.Join(notDir, LockFileName)); held || err == nil {
		t.Fatalf("ENOTDIR ProbeLock = (%v, %v), want (false, err)", held, err)
	}

	symDir := filepath.Join(dir, "symdir")
	if err := os.Symlink(dir, symDir); err != nil {
		t.Fatal(err)
	}
	if held, err := ProbeLock(filepath.Join(symDir, LockFileName)); held || !IsCode(err, ErrCodeUnsafeHostRoot) {
		t.Fatalf("symlink dir ProbeLock = (%v, %v), want unsafe_host_root", held, err)
	}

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

func TestSharedGroupLockDirAllows0660AndRejectsWorldAccessibleDir(t *testing.T) {
	sharedDir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(sharedDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sharedDir, 0o770); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(sharedDir, LockFileName)
	statePath := filepath.Join(sharedDir, StateFileName)
	lk, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("Acquire in 0770 shared dir: %v", err)
	}
	lInfo, err := os.Lstat(lockPath)
	if err != nil || lInfo.Mode().Perm() != 0o660 {
		_ = lk.Release()
		t.Fatalf("shared lock file mode = (%v, %v), want 0660", lInfo, err)
	}
	sInfo, err := os.Lstat(statePath)
	if err != nil || sInfo.Mode().Perm() != 0o660 {
		_ = lk.Release()
		t.Fatalf("shared state file mode = (%v, %v), want 0660", sInfo, err)
	}
	if held, pErr := ProbeLock(lockPath); pErr != nil || !held {
		_ = lk.Release()
		t.Fatalf("ProbeLock in 0770 shared dir = (%v, %v), want (true, nil)", held, pErr)
	}
	if _, err := lk.MarkDirty("run-shared-1", "http://127.0.0.1:8080", 123, 456, "req-1", "run"); err != nil {
		_ = lk.Release()
		t.Fatalf("MarkDirty in 0770 shared dir: %v", err)
	}
	if err := lk.MarkClean(); err != nil {
		_ = lk.Release()
		t.Fatalf("MarkClean in 0770 shared dir: %v", err)
	}
	if err := lk.Release(); err != nil {
		t.Fatalf("Release in 0770 shared dir: %v", err)
	}

	worldDir := filepath.Join(t.TempDir(), "world")
	if err := os.Mkdir(worldDir, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(worldDir, 0o775); err != nil {
		t.Fatal(err)
	}
	wLock := filepath.Join(worldDir, LockFileName)
	if err := os.WriteFile(wLock, nil, 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wLock, 0o660); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(wLock, filepath.Join(worldDir, StateFileName)); !IsCode(err, ErrCodeUnsafeHostLock) {
		t.Fatalf("0660 lock in 0775 world-accessible dir err = %v, want unsafe_host_lock", err)
	}

	privInShared := filepath.Join(t.TempDir(), "shared-priv")
	if err := os.Mkdir(privInShared, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(privInShared, 0o770); err != nil {
		t.Fatal(err)
	}
	pLock := filepath.Join(privInShared, LockFileName)
	if err := os.WriteFile(pLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(pLock, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(pLock, filepath.Join(privInShared, StateFileName)); !IsCode(err, ErrCodeUnsafeHostLock) {
		t.Fatalf("0600 lock in 0770 shared dir err = %v, want unsafe_host_lock", err)
	}
}
