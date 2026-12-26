package hostlock

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	transientProbeRetryWindow = 100 * time.Millisecond
	transientProbeMaxBackoff  = 2 * time.Millisecond
)

type lockGateEntry struct {
	mu   sync.RWMutex
	refs int
}

type lockGateTable struct {
	mu      sync.Mutex
	entries map[fileIdentity]*lockGateEntry
}

var hostLockGates lockGateTable

func (t *lockGateTable) acquire(id fileIdentity) *lockGateEntry {
	t.mu.Lock()
	if t.entries == nil {
		t.entries = make(map[fileIdentity]*lockGateEntry)
	}
	e := t.entries[id]
	if e == nil {
		e = &lockGateEntry{}
		t.entries[id] = e
	}
	e.refs++
	t.mu.Unlock()
	return e
}

func (t *lockGateTable) release(id fileIdentity, e *lockGateEntry) {
	t.mu.Lock()
	e.refs--
	if e.refs == 0 && t.entries[id] == e {
		delete(t.entries, id)
	}
	t.mu.Unlock()
}

func ResolveDefaultLockPath() (string, error) {
	dir, err := ResolveDefaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, LockFileName), nil
}

func ResolveDefaultStatePath() (string, error) {
	dir, err := ResolveDefaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, StateFileName), nil
}

func DefaultDir() string { dir, _ := ResolveDefaultDir(); return dir }

func DefaultLockPath() string {
	if dir := DefaultDir(); dir != "" {
		return filepath.Join(dir, LockFileName)
	}
	return ""
}

func DefaultStatePath() string {
	if dir := DefaultDir(); dir != "" {
		return filepath.Join(dir, StateFileName)
	}
	return ""
}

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

// Acquire takes a non-blocking exclusive host lock, initializes a missing state file, and validates it.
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
	return &Lock{lockPath: lockPath, statePath: statePath, handle: handle, state: st.clone()}, nil
}

func loadOrInitStateBytes(statePath string) ([]byte, error) {
	raw, err := ReadStateBytes(statePath)
	if err != nil || raw != nil {
		return raw, err
	}
	initBytes, err := (State{SchemaVersion: SchemaVersion}).MarshalCanonical()
	if err != nil {
		return nil, err
	}
	if err := publishStateBytes(statePath, initBytes, false); err != nil {
		return nil, err
	}
	if raw, err = ReadStateBytes(statePath); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, newError(ErrCodeStateUnreadable, "initialized host state disappeared", nil)
	}
	return raw, nil
}

func (l *Lock) State() State {
	if l == nil {
		return State{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state.clone()
}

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

func (l *Lock) WriteCount() int64 {
	if l == nil {
		return 0
	}
	return l.writes.Load()
}

// MarkDirty records an active dirty session bound to a server process identity and returns dirty_token.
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
		SchemaVersion: SchemaVersion, Dirty: true, DirtyToken: token, RunID: runID, Kind: kind,
		Endpoint: endpoint, ServerPID: serverPID, ProcessStartTicks: startTicks, RequestID: requestID, LocalService: local,
	}
	if err := l.writeLocked(next); err != nil {
		if isStatePublished(err) {
			return token, err
		}
		return "", err
	}
	return token, nil
}

// MarkClean marks persisted state clean while retaining prior dirty metadata and local_service.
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
func (l *Lock) AdmitLocalService(scopeSHA256 string, svc ServiceProcess) error {
	if l == nil {
		return newError(ErrCodeLockNotHeld, "host lock is not held", nil)
	}
	local := &LocalService{Definition: LocalServiceDefinition, ScopeSHA256: scopeSHA256, Service: cloneServiceProcess(svc)}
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

// VerifyManualRecovery verifies bound dirty-host manual recovery preconditions.
func (l *Lock) VerifyManualRecovery(token, note string, newEndpointPID, newStartTicks int64, isAlive func(pid, startTicks int64) (bool, error)) error {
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
	if !old.Dirty || token == "" || token != old.DirtyToken || strings.TrimSpace(note) == "" || isAlive == nil {
		return newError(ErrCodeInvalidRecovery, "recovery token, note, or liveness checker invalid", nil)
	}
	checkGone := func(pid, ticks int64, code string) error {
		alive, err := isAlive(pid, ticks)
		if err != nil {
			return err
		}
		if alive {
			return newError(code, fmt.Sprintf("process pid=%d start_ticks=%d is still alive", pid, ticks), nil)
		}
		return nil
	}
	if err := checkGone(old.ServerPID, old.ProcessStartTicks, ErrCodeOldServiceAlive); err != nil {
		return err
	}
	if old.LocalService != nil {
		if err := checkGone(old.LocalService.Service.PID, old.LocalService.Service.StartTicks, ErrCodePreviousLocalAlive); err != nil {
			return err
		}
		for _, w := range old.LocalService.Service.Workers {
			if err := checkGone(w.PID, w.StartTicks, ErrCodePreviousLocalAlive); err != nil {
				return err
			}
		}
	}
	if newEndpointPID <= 0 || newStartTicks <= 0 || (newEndpointPID == old.ServerPID && newStartTicks == old.ProcessStartTicks) {
		return newError(ErrCodeRecoveryNeedsNewProc, "recovery requires a new server process identity", nil)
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

func ReadStateFile(statePath string) (*State, error) {
	raw, err := ReadStateBytes(statePath)
	if err != nil || raw == nil {
		return nil, err
	}
	return ParseState(raw)
}

func ProbeLock(lockPath string) (bool, error) {
	if strings.TrimSpace(lockPath) == "" {
		return false, nil
	}
	return probeLockFile(lockPath)
}

// CheckAdmission performs a non-destructive read-only admission check against lockPath and statePath.
func CheckAdmission(lockPath, statePath string) Admission {
	if strings.TrimSpace(lockPath) != "" {
		held, err := ProbeLock(lockPath)
		if err != nil {
			var hlErr *Error
			if errors.As(err, &hlErr) && (hlErr.Code == ErrCodeUnsafeHostLock || hlErr.Code == ErrCodeUnsafeHostRoot) {
				return Admission{Reason: hlErr.Code}
			}
			return Admission{Reason: fmt.Sprintf("host_lock_probe_error: %v", err)}
		}
		if held {
			return Admission{Reason: ErrCodeLockHeld}
		}
	}
	if strings.TrimSpace(statePath) == "" {
		return Admission{Allowed: true, Reason: "clean_no_state"}
	}
	st, err := ReadStateFile(statePath)
	if err != nil {
		var hlErr *Error
		if errors.As(err, &hlErr) {
			return Admission{Reason: hlErr.Code}
		}
		return Admission{Reason: fmt.Sprintf("host_state_unreadable: %v", err)}
	}
	if st == nil {
		return Admission{Allowed: true, Reason: "clean_no_state"}
	}
	if st.Dirty {
		return Admission{Reason: "host_state_dirty", Dirty: true, DirtyToken: st.DirtyToken, RunID: st.RunID}
	}
	return Admission{Allowed: true, Reason: "clean", DirtyToken: st.DirtyToken, RunID: st.RunID}
}

func newUUIDHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("hostlock: crypto/rand failed: " + err.Error())
	}
	b[6], b[8] = (b[6]&0x0f)|0x40, (b[8]&0x3f)|0x80
	return hex.EncodeToString(b[:])
}
