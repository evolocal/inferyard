package hostlock

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

// Lock holds an exclusive host-wide lock paired with its crash-persistent state file.
type Lock struct {
	mu           sync.Mutex
	lockPath     string
	statePath    string
	handle       *osLockHandle
	state        State
	localService *LocalService
	writes       atomic.Int64
}

// Acquire takes a non-blocking exclusive host lock, initializes a missing state file
// cleanly with overwrite=false, and reads/validates the persisted state.
func Acquire(lockPath, statePath string) (*Lock, error) {
	if strings.TrimSpace(lockPath) == "" || strings.TrimSpace(statePath) == "" {
		return nil, newError(ErrCodeLockUnavailable, "lockPath and statePath are required", nil)
	}
	handle, err := acquireLockHandle(lockPath)
	if err != nil {
		return nil, err
	}
	raw, err := loadOrInitStateBytes(statePath)
	if err != nil {
		_ = handle.release()
		return nil, err
	}
	st, err := ParseState(raw)
	if err != nil {
		_ = handle.release()
		return nil, err
	}
	return &Lock{
		lockPath:  lockPath,
		statePath: statePath,
		handle:    handle,
		state:     st.clone(),
	}, nil
}

func loadOrInitStateBytes(statePath string) ([]byte, error) {
	raw, err := ReadStateBytes(statePath)
	if err != nil {
		return nil, err
	}
	if raw != nil {
		return raw, nil
	}
	initBytes, err := (State{SchemaVersion: SchemaVersion, Dirty: false}).MarshalCanonical()
	if err != nil {
		return nil, err
	}
	if err := publishStateBytes(statePath, initBytes, false); err != nil {
		return nil, err
	}
	raw, err = ReadStateBytes(statePath)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, newError(ErrCodeStateUnreadable, "initialized host state disappeared", nil)
	}
	return raw, nil
}

// State returns a defensive copy of the currently persisted host state.
func (l *Lock) State() State {
	if l == nil {
		return State{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state.clone()
}

// Write verifies lock ownership and identity, validates next, and atomically publishes it.
func (l *Lock) Write(next State) error {
	if l == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writeLocked(next)
}

func (l *Lock) writeLocked(next State) error {
	if l.handle == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	if err := l.handle.checkIdentity(); err != nil {
		return err
	}
	raw, err := next.MarshalCanonical()
	if err != nil {
		return err
	}
	if err := publishStateBytes(l.statePath, raw, true); err != nil {
		if isStatePublished(err) {
			l.writes.Add(1)
			l.state = next.clone()
		}
		return err
	}
	l.writes.Add(1)
	l.state = next.clone()
	return nil
}

func isStatePublished(err error) bool {
	var hlErr *Error
	return errors.As(err, &hlErr) && hlErr.published
}

// WriteCount returns the number of atomic host-state.json writes published by this Lock handle.
func (l *Lock) WriteCount() int64 {
	if l == nil {
		return 0
	}
	return l.writes.Load()
}

// MarkDirty records an active dirty session bound to a specific server process identity
// and returns the newly minted 32-hex dirty_token.
func (l *Lock) MarkDirty(runID, endpoint string, serverPID, startTicks int64, requestID, kind string) (string, error) {
	if l == nil {
		return "", newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	if kind == "" {
		kind = "run"
	}
	token := newUUIDHex()
	l.mu.Lock()
	defer l.mu.Unlock()
	local := l.localService.clone()
	if local == nil {
		local = l.state.LocalService.clone()
	}
	next := State{
		SchemaVersion:     SchemaVersion,
		Dirty:             true,
		DirtyToken:        token,
		RunID:             runID,
		Kind:              kind,
		Endpoint:          endpoint,
		ServerPID:         serverPID,
		ProcessStartTicks: startTicks,
		RequestID:         requestID,
		LocalService:      local,
	}
	if err := l.writeLocked(next); err != nil {
		if isStatePublished(err) {
			return token, err
		}
		return "", err
	}
	return token, nil
}

// MarkClean marks the persisted state clean while retaining prior dirty metadata and local_service.
func (l *Lock) MarkClean() error {
	if l == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	updated := l.state.clone()
	updated.Dirty = false
	if l.localService != nil {
		updated.LocalService = l.localService.clone()
	}
	return l.writeLocked(updated)
}

// AdmitLocalService binds a local-host-service.v1 scope and process tree to the lock.
// Matches local_host.py: persists immediately when the current state is clean; defers
// publication until the next MarkDirty/MarkClean when the host is currently dirty.
func (l *Lock) AdmitLocalService(scopeSHA256 string, svc ServiceProcess) error {
	if l == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	local := &LocalService{
		Definition:  LocalServiceDefinition,
		ScopeSHA256: scopeSHA256,
		Service:     cloneServiceProcess(svc),
	}
	if err := validateLocalServiceStruct(local); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	if l.state.Dirty {
		if err := l.handle.checkIdentity(); err != nil {
			return err
		}
		l.localService = local.clone()
		return nil
	}
	updated := l.state.clone()
	updated.LocalService = local.clone()
	if err := l.writeLocked(updated); err != nil {
		if isStatePublished(err) {
			l.localService = local.clone()
		}
		return err
	}
	l.localService = local.clone()
	return nil
}

// VerifyManualRecovery verifies bound dirty-host manual recovery preconditions matching lock.py.
func (l *Lock) VerifyManualRecovery(
	token, note string,
	newEndpointPID, newStartTicks int64,
	isAlive func(pid, startTicks int64) (bool, error),
) error {
	if l == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	l.mu.Lock()
	if l.handle == nil {
		l.mu.Unlock()
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	old := l.state.clone()
	l.mu.Unlock()
	if err := checkRecoveryConfirmation(old, token, note, isAlive); err != nil {
		return err
	}
	if err := requireProcessGone(old.ServerPID, old.ProcessStartTicks, ErrCodeOldServiceAlive, isAlive); err != nil {
		return err
	}
	if old.LocalService != nil {
		if err := requireLocalServiceGone(old.LocalService.Service, isAlive); err != nil {
			return err
		}
	}
	if !isValidNewEndpoint(old, newEndpointPID, newStartTicks) {
		return newError(ErrCodeRecoveryNeedsNewProc, "recovery requires a new server process identity", nil)
	}
	return nil
}

func checkRecoveryConfirmation(old State, token, note string, isAlive func(int64, int64) (bool, error)) error {
	if !old.Dirty || token == "" || token != old.DirtyToken || strings.TrimSpace(note) == "" {
		return newError(ErrCodeInvalidRecovery, "recovery token or note does not match dirty state", nil)
	}
	if isAlive == nil {
		return newError(ErrCodeInvalidRecovery, "process liveness checker is required", nil)
	}
	return nil
}

func isValidNewEndpoint(old State, newPID, newTicks int64) bool {
	if newPID <= 0 || newTicks <= 0 {
		return false
	}
	return newPID != old.ServerPID || newTicks != old.ProcessStartTicks
}

func requireProcessGone(pid, ticks int64, aliveCode string, isAlive func(int64, int64) (bool, error)) error {
	alive, err := isAlive(pid, ticks)
	if err != nil {
		return err
	}
	if alive {
		return newError(aliveCode, fmt.Sprintf("process pid=%d start_ticks=%d is still alive", pid, ticks), nil)
	}
	return nil
}

func requireLocalServiceGone(svc ServiceProcess, isAlive func(int64, int64) (bool, error)) error {
	if err := requireProcessGone(svc.PID, svc.StartTicks, ErrCodePreviousLocalAlive, isAlive); err != nil {
		return err
	}
	for _, w := range svc.Workers {
		if err := requireProcessGone(w.PID, w.StartTicks, ErrCodePreviousLocalAlive, isAlive); err != nil {
			return err
		}
	}
	return nil
}

// Release unlocks and closes the underlying lock descriptor without unlinking the lock file.
func (l *Lock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle == nil {
		return nil
	}
	h := l.handle
	l.handle = nil
	return h.release()
}

// ReadStateFile reads and strictly validates statePath. Returns (nil, nil) if missing.
func ReadStateFile(statePath string) (*State, error) {
	raw, err := ReadStateBytes(statePath)
	if err != nil || raw == nil {
		return nil, err
	}
	return ParseState(raw)
}

// ProbeLock non-blockingly reports whether an external process holds lockPath.
// Returns (false, nil) if lockPath is empty or does not exist.
func ProbeLock(lockPath string) (bool, error) {
	if strings.TrimSpace(lockPath) == "" {
		return false, nil
	}
	return probeLockFile(lockPath)
}

// CheckAdmission performs a non-destructive read-only admission check against lockPath and statePath.
func CheckAdmission(lockPath, statePath string) Admission {
	if strings.TrimSpace(lockPath) != "" {
		if blocked, adm := checkLockAdmission(lockPath); blocked {
			return adm
		}
	}
	return checkStateAdmission(statePath)
}

func checkLockAdmission(lockPath string) (bool, Admission) {
	held, err := ProbeLock(lockPath)
	if err != nil {
		var hlErr *Error
		if errors.As(err, &hlErr) && (hlErr.Code == ErrCodeUnsafeHostLock || hlErr.Code == ErrCodeUnsafeHostRoot) {
			return true, Admission{Allowed: false, Reason: hlErr.Code}
		}
		return true, Admission{Allowed: false, Reason: fmt.Sprintf("host_lock_probe_error: %v", err)}
	}
	if held {
		return true, Admission{Allowed: false, Reason: ErrCodeLockHeld}
	}
	return false, Admission{}
}

func checkStateAdmission(statePath string) Admission {
	if strings.TrimSpace(statePath) == "" {
		return Admission{Allowed: true, Reason: "clean_no_state"}
	}
	st, err := ReadStateFile(statePath)
	if err != nil {
		var hlErr *Error
		if errors.As(err, &hlErr) {
			return Admission{Allowed: false, Reason: hlErr.Code}
		}
		return Admission{Allowed: false, Reason: fmt.Sprintf("host_state_unreadable: %v", err)}
	}
	if st == nil {
		return Admission{Allowed: true, Reason: "clean_no_state"}
	}
	if st.Dirty {
		return Admission{
			Allowed:    false,
			Reason:     "host_state_dirty",
			Dirty:      true,
			DirtyToken: st.DirtyToken,
			RunID:      st.RunID,
		}
	}
	return Admission{
		Allowed:    true,
		Reason:     "clean",
		Dirty:      false,
		DirtyToken: st.DirtyToken,
		RunID:      st.RunID,
	}
}

func newUUIDHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("hostlock: crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}
