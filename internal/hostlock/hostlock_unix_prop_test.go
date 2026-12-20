//go:build !windows

package hostlock

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
	"pgregory.net/rapid"
)

type hostLockStateMachine struct {
	lock        *Lock
	lockPath    string
	statePath   string
	failSync    bool
	released    bool
	idSwapped   bool
	expected    State
	expectedLoc *LocalService
	writeCount  int64
}

func (m *hostLockStateMachine) init(rt *rapid.T, baseDir string) {
	dir, err := os.MkdirTemp(baseDir, "hl-sm-*")
	if err != nil {
		rt.Fatal(err)
	}
	m.lockPath = filepath.Join(dir, LockFileName)
	m.statePath = filepath.Join(dir, StateFileName)
	lk, err := Acquire(m.lockPath, m.statePath)
	if err != nil {
		rt.Fatalf("Acquire: %v", err)
	}
	m.lock = lk
	m.expected = lk.State()
	m.expectedLoc = nil
	m.writeCount = 0
	m.failSync = false
	m.released = false
	m.idSwapped = false
	rt.Cleanup(func() {
		_ = lk.Release()
		_ = os.RemoveAll(dir)
	})
}

func (m *hostLockStateMachine) ToggleSyncFailure(rt *rapid.T) {
	m.failSync = rapid.Bool().Draw(rt, "fail_sync")
	if m.failSync {
		syncDirectoryFn = func(string) error { return errors.New("injected fsync failure") }
	} else {
		syncDirectoryFn = syncDirectory
	}
}

func (m *hostLockStateMachine) MarkDirty(rt *rapid.T) {
	runID := "run-" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "run_id")
	pid := rapid.Int64Range(1, 99999).Draw(rt, "pid")
	ticks := rapid.Int64Range(1, 999999).Draw(rt, "ticks")
	reqID := "req-" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "req_id")
	kind := rapid.SampledFrom([]string{"", "run", "check"}).Draw(rt, "kind")
	wantKind := kind
	if wantKind == "" {
		wantKind = "run"
	}

	tok, err := m.lock.MarkDirty(runID, "http://127.0.0.1:8080", pid, ticks, reqID, kind)
	if m.released {
		if !IsCode(err, ErrCodeLockNotHeld) || tok != "" {
			rt.Fatalf("MarkDirty after Release = (%q, %v), want empty + host_lock_not_held", tok, err)
		}
		return
	}
	if m.idSwapped {
		if !IsCode(err, ErrCodeIdentityChanged) || tok != "" {
			rt.Fatalf("MarkDirty after inode swap = (%q, %v), want empty + identity_changed", tok, err)
		}
		return
	}
	if len(tok) != 32 {
		rt.Fatalf("expected 32-hex dirty token, got %q (err=%v)", tok, err)
	}
	if m.failSync {
		if !IsCode(err, ErrCodeAtomicWriteFailed) || !isStatePublished(err) {
			rt.Fatalf("MarkDirty under sync failure = %v, want published atomic_write_failed", err)
		}
	} else if err != nil {
		rt.Fatalf("MarkDirty failed unexpectedly: %v", err)
	}
	loc := m.expectedLoc.clone()
	if loc == nil {
		loc = m.expected.LocalService.clone()
	}
	m.expected = State{
		SchemaVersion:     SchemaVersion,
		Dirty:             true,
		DirtyToken:        tok,
		RunID:             runID,
		Kind:              wantKind,
		Endpoint:          "http://127.0.0.1:8080",
		ServerPID:         pid,
		ProcessStartTicks: ticks,
		RequestID:         reqID,
		LocalService:      loc,
	}
	m.writeCount++
}

func (m *hostLockStateMachine) MarkClean(rt *rapid.T) {
	err := m.lock.MarkClean()
	if m.released {
		if !IsCode(err, ErrCodeLockNotHeld) {
			rt.Fatalf("MarkClean after Release = %v, want host_lock_not_held", err)
		}
		return
	}
	if m.idSwapped {
		if !IsCode(err, ErrCodeIdentityChanged) {
			rt.Fatalf("MarkClean after inode swap = %v, want identity_changed", err)
		}
		return
	}
	if m.failSync {
		if !IsCode(err, ErrCodeAtomicWriteFailed) || !isStatePublished(err) {
			rt.Fatalf("MarkClean under sync failure = %v, want published atomic_write_failed", err)
		}
	} else if err != nil {
		rt.Fatalf("MarkClean failed unexpectedly: %v", err)
	}
	m.expected.Dirty = false
	if m.expectedLoc != nil {
		m.expected.LocalService = m.expectedLoc.clone()
	}
	m.writeCount++
}

func (m *hostLockStateMachine) AdmitLocalService(rt *rapid.T) {
	valid := rapid.Bool().Draw(rt, "valid_local")
	scope := testScopeSHA
	pid := rapid.Int64Range(1, 50000).Draw(rt, "loc_pid")
	ticks := rapid.Int64Range(1, 500000).Draw(rt, "loc_ticks")
	if !valid {
		if rapid.Bool().Draw(rt, "bad_scope") {
			scope = "not-a-hex-sha"
		} else {
			pid = 0
		}
	}
	svc := ServiceProcess{PID: pid, StartTicks: ticks, Workers: []WorkerProcess{}}
	err := m.lock.AdmitLocalService(scope, svc)
	if !valid {
		if !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("invalid AdmitLocalService = %v, want invalid_host_state", err)
		}
		return
	}
	if m.released {
		if !IsCode(err, ErrCodeLockNotHeld) {
			rt.Fatalf("AdmitLocalService after Release = %v, want host_lock_not_held", err)
		}
		return
	}
	if m.idSwapped {
		if !IsCode(err, ErrCodeIdentityChanged) {
			rt.Fatalf("AdmitLocalService after inode swap = %v, want identity_changed", err)
		}
		return
	}
	loc := &LocalService{
		Definition:  LocalServiceDefinition,
		ScopeSHA256: scope,
		Service:     cloneServiceProcess(svc),
	}
	if m.expected.Dirty {
		if err != nil {
			rt.Fatalf("AdmitLocalService while dirty failed: %v", err)
		}
		m.expectedLoc = loc
		return
	}
	if m.failSync {
		if !IsCode(err, ErrCodeAtomicWriteFailed) || !isStatePublished(err) {
			rt.Fatalf("AdmitLocalService while clean under sync failure = %v, want published atomic_write_failed", err)
		}
	} else if err != nil {
		rt.Fatalf("AdmitLocalService while clean failed: %v", err)
	}
	m.expected.LocalService = loc.clone()
	m.expectedLoc = loc
	m.writeCount++
}

func (m *hostLockStateMachine) WriteInvalid(rt *rapid.T) {
	bad := State{SchemaVersion: 99, Dirty: false}
	err := m.lock.Write(bad)
	if m.released {
		if !IsCode(err, ErrCodeLockNotHeld) {
			rt.Fatalf("Write after Release = %v, want host_lock_not_held", err)
		}
		return
	}
	if m.idSwapped {
		if !IsCode(err, ErrCodeIdentityChanged) {
			rt.Fatalf("Write after inode swap = %v, want identity_changed", err)
		}
		return
	}
	if !IsCode(err, ErrCodeInvalidHostState) {
		rt.Fatalf("Write invalid state = %v, want invalid_host_state", err)
	}
}

func (m *hostLockStateMachine) SwapLockInode(rt *rapid.T) {
	if m.released || m.idSwapped {
		return
	}
	if err := os.Remove(m.lockPath); err != nil {
		rt.Fatal(err)
	}
	if err := os.WriteFile(m.lockPath, nil, 0o600); err != nil {
		rt.Fatal(err)
	}
	m.idSwapped = true
}

func (m *hostLockStateMachine) Release(rt *rapid.T) {
	if err := m.lock.Release(); err != nil {
		rt.Fatalf("Release failed: %v", err)
	}
	m.released = true
}

func (m *hostLockStateMachine) Check(rt *rapid.T) {
	mem := m.lock.State()
	if !reflect.DeepEqual(mem, m.expected) {
		rt.Fatalf("in-memory Lock.State mismatch:\n  got =%+v\n  want=%+v", mem, m.expected)
	}
	if gotW := m.lock.WriteCount(); gotW != m.writeCount {
		rt.Fatalf("WriteCount = %d, want %d", gotW, m.writeCount)
	}
	disk, err := ReadStateFile(m.statePath)
	if err != nil || disk == nil {
		rt.Fatalf("ReadStateFile failed: (%+v, %v)", disk, err)
	}
	if !reflect.DeepEqual(*disk, m.expected) {
		rt.Fatalf("on-disk state mismatch:\n  disk=%+v\n  want=%+v", *disk, m.expected)
	}
	m.lock.mu.Lock()
	gotLoc := m.lock.localService.clone()
	m.lock.mu.Unlock()
	if !reflect.DeepEqual(gotLoc, m.expectedLoc) {
		rt.Fatalf("lock.localService mismatch:\n  got =%+v\n  want=%+v", gotLoc, m.expectedLoc)
	}
}

// TestPropHostLockStateMachineAndPostPublishConsistency covers INF-696-hostlock-01.
func TestPropHostLockStateMachineAndPostPublishConsistency(t *testing.T) {
	base := t.TempDir()
	origSync := syncDirectoryFn
	t.Cleanup(func() { syncDirectoryFn = origSync })

	rapid.Check(t, func(rt *rapid.T) {
		syncDirectoryFn = origSync
		rt.Cleanup(func() { syncDirectoryFn = origSync })

		sm := &hostLockStateMachine{}
		sm.init(rt, base)
		rt.Repeat(rapid.StateMachineActions(sm))
	})
}

// TestPropHostLockPublishNoReplaceAtomicity covers INF-696-hostlock-02.
func TestPropHostLockPublishNoReplaceAtomicity(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "norep-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		statePath := filepath.Join(dir, StateFileName)
		nWriters := rapid.IntRange(1, 6).Draw(rt, "n_writers")
		payloads := make([][]byte, nWriters)
		for i := 0; i < nWriters; i++ {
			tag := rapid.StringMatching(`[a-z0-9]{4,16}`).Draw(rt, fmt.Sprintf("p_%d", i))
			payloads[i] = []byte(fmt.Sprintf(`{"writer":%d,"tag":%q}`+"\n", i, tag))
		}

		start := make(chan struct{})
		var wins atomic.Int32
		var winnerIdx atomic.Int32
		winnerIdx.Store(-1)
		var wg sync.WaitGroup
		errs := make([]error, nWriters)

		for i := 0; i < nWriters; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				err := publishStateBytes(statePath, payloads[idx], false)
				errs[idx] = err
				if err == nil {
					wins.Add(1)
					winnerIdx.Store(int32(idx))
				}
			}(i)
		}
		close(start)
		wg.Wait()

		if wins.Load() != 1 {
			rt.Fatalf("expected exactly 1 exclusive publish winner among %d writers, got %d (errs=%v)", nWriters, wins.Load(), errs)
		}
		win := int(winnerIdx.Load())
		for i, e := range errs {
			if i != win && !IsCode(e, ErrCodeAtomicWriteFailed) {
				rt.Fatalf("loser %d got err=%v, want atomic_write_failed", i, e)
			}
		}

		gotBytes, err := os.ReadFile(statePath)
		if err != nil {
			rt.Fatalf("ReadFile winner state: %v", err)
		}
		if !bytes.Equal(gotBytes, payloads[win]) {
			rt.Fatalf("winner content mismatch:\n  got =%q\n  want=%q", string(gotBytes), string(payloads[win]))
		}
		info, err := os.Lstat(statePath)
		if err != nil {
			rt.Fatalf("Lstat winner state: %v", err)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || uint64(st.Nlink) != 1 || info.Mode().Perm() != 0o600 {
			rt.Fatalf("expected nlink==1 and mode 0600, got ok=%v nlink=%d perm=%o", ok, st.Nlink, info.Mode().Perm())
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			rt.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != StateFileName {
			rt.Fatalf("stray temp files left in %s: %v", dir, entries)
		}

		// Subsequent overwrite=false call must fail without mutating existing file or leaving temp files.
		competing := []byte(`{"overwrite":"attempt"}` + "\n")
		if err := publishStateBytes(statePath, competing, false); !IsCode(err, ErrCodeAtomicWriteFailed) {
			rt.Fatalf("subsequent overwrite=false got %v, want atomic_write_failed", err)
		}
		afterBytes, err := os.ReadFile(statePath)
		if err != nil || !bytes.Equal(afterBytes, payloads[win]) {
			rt.Fatalf("existing state mutated after rejected overwrite=false")
		}
		entries, err = os.ReadDir(dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != StateFileName {
			rt.Fatalf("stray temp files after rejected overwrite=false: %v (err=%v)", entries, err)
		}
	})
}

// TestPropHostLockUnixOpenAndProbeSafety covers INF-696-hostlock-03.
func TestPropHostLockUnixOpenAndProbeSafety(t *testing.T) {
	base := t.TempDir()
	setups := []string{"fresh_regular", "fifo_at_lock", "symlink_at_lock", "symlink_parent_dir", "regular_file_parent"}

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "uopen-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		setup := rapid.SampledFrom(setups).Draw(rt, "setup")
		switch setup {
		case "fresh_regular":
			lockPath := filepath.Join(dir, LockFileName)
			f, err := openLockFileNoFollow(lockPath)
			if err != nil {
				rt.Fatalf("fresh openLockFileNoFollow: %v", err)
			}
			info, err := f.Stat()
			if err != nil || info.Mode().Perm() != 0o600 {
				_ = f.Close()
				rt.Fatalf("fresh lock mode = %o (err=%v), want 0600", info.Mode().Perm(), err)
			}
			if err := flockExclusiveNB(f); err != nil {
				_ = f.Close()
				rt.Fatalf("flockExclusiveNB on fresh lock: %v", err)
			}
			held, err := probeLockFile(lockPath)
			if err != nil || !held {
				_ = f.Close()
				rt.Fatalf("probeLockFile while held = (%v, %v), want (true, nil)", held, err)
			}
			_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
			_ = f.Close()
			held, err = probeLockFile(lockPath)
			if err != nil || held {
				rt.Fatalf("probeLockFile after unlock = (%v, %v), want (false, nil)", held, err)
			}

		case "fifo_at_lock":
			fifoPath := filepath.Join(dir, LockFileName)
			if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
				rt.Fatalf("Mkfifo: %v", err)
			}
			// O_NONBLOCK ensures neither openLockFileNoFollow nor probeLockFile hangs.
			if f, err := openLockFileNoFollow(fifoPath); err == nil {
				_ = f.Close()
			}
			if held, err := probeLockFile(fifoPath); held || !IsCode(err, ErrCodeUnsafeHostLock) {
				rt.Fatalf("FIFO probeLockFile = (%v, %v), want (false, unsafe_host_lock)", held, err)
			}
			if _, err := Acquire(fifoPath, filepath.Join(dir, StateFileName)); !IsCode(err, ErrCodeUnsafeHostLock) {
				rt.Fatalf("FIFO Acquire = %v, want unsafe_host_lock", err)
			}

		case "symlink_at_lock":
			realTarget := filepath.Join(dir, "real.lock")
			if err := os.WriteFile(realTarget, nil, 0o600); err != nil {
				rt.Fatal(err)
			}
			symLock := filepath.Join(dir, LockFileName)
			if err := os.Symlink(realTarget, symLock); err != nil {
				rt.Fatal(err)
			}
			if f, err := openLockFileNoFollow(symLock); err == nil || !IsCode(err, ErrCodeUnsafeHostLock) {
				if f != nil {
					_ = f.Close()
				}
				rt.Fatalf("symlink openLockFileNoFollow = (%v, %v), want unsafe_host_lock", f, err)
			}
			if held, err := probeLockFile(symLock); held || !IsCode(err, ErrCodeUnsafeHostLock) {
				rt.Fatalf("symlink probeLockFile = (%v, %v), want (false, unsafe_host_lock)", held, err)
			}

		case "symlink_parent_dir":
			symDir := filepath.Join(dir, "symdir")
			if err := os.Symlink(dir, symDir); err != nil {
				rt.Fatal(err)
			}
			lockPath := filepath.Join(symDir, LockFileName)
			if held, err := probeLockFile(lockPath); held || !IsCode(err, ErrCodeUnsafeHostRoot) {
				rt.Fatalf("symlink parent probeLockFile = (%v, %v), want (false, unsafe_host_root)", held, err)
			}
			if _, err := Acquire(lockPath, filepath.Join(symDir, StateFileName)); !IsCode(err, ErrCodeUnsafeHostRoot) {
				rt.Fatalf("symlink parent Acquire = %v, want unsafe_host_root", err)
			}

		case "regular_file_parent":
			fileParent := filepath.Join(dir, "not-a-dir")
			if err := os.WriteFile(fileParent, []byte("x"), 0o600); err != nil {
				rt.Fatal(err)
			}
			lockPath := filepath.Join(fileParent, LockFileName)
			if f, err := openLockFileNoFollow(lockPath); err == nil || !IsCode(err, ErrCodeLockUnavailable) {
				if f != nil {
					_ = f.Close()
				}
				rt.Fatalf("ENOTDIR openLockFileNoFollow = (%v, %v), want host_lock_unavailable", f, err)
			}
			if held, err := probeLockFile(lockPath); held || !IsCode(err, ErrCodeUnsafeHostRoot) {
				rt.Fatalf("ENOTDIR probeLockFile = (%v, %v), want (false, unsafe_host_root)", held, err)
			}
		}
	})
}
