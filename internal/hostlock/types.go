package hostlock

import "errors"

const (
	// SchemaVersion is the only supported host state schema version.
	SchemaVersion = 1
	// LocalServiceDefinition identifies the local_service schema payload.
	LocalServiceDefinition = "local-host-service.v1"
	// MaxStateBytes caps bounded host state reads at 1 MiB.
	MaxStateBytes = 1024 * 1024
	// LockFileName is the fixed host lock filename.
	LockFileName = "inferyard-host.lock"
	// StateFileName is the fixed host state filename.
	StateFileName = "inferyard-host.state.json"
)

const (
	ErrCodeLockHeld               = "host_lock_held"
	ErrCodeLockUnavailable        = "host_lock_unavailable"
	ErrCodeLockNotHeld            = "host_lock_not_held"
	ErrCodeUnsafeHostRoot         = "unsafe_host_root"
	ErrCodeUnsafeHostLock         = "unsafe_host_lock"
	ErrCodeUnsafeHostState        = "unsafe_host_state"
	ErrCodeStateUnreadable        = "host_state_unreadable"
	ErrCodeStateSizeLimit         = "host_state_size_limit"
	ErrCodeStateChangedDuringRead = "host_state_changed_during_read"
	ErrCodeIdentityChanged        = "host_state_identity_changed"
	ErrCodeInvalidHostState       = "invalid_host_state"
	ErrCodeAtomicWriteFailed      = "atomic_write_failed"
	ErrCodeInvalidRecovery        = "invalid_recovery_confirmation"
	ErrCodeOldServiceAlive        = "old_service_still_alive"
	ErrCodePreviousLocalAlive     = "previous_local_process_still_alive"
	ErrCodeRecoveryNeedsNewProc   = "recovery_requires_new_process"
	ErrCodeCommonDataUnavailable  = "windows_common_data_unavailable"
)

// Error represents a structured host-lock or host-state error with a stable machine code.
type Error struct {
	Code      string
	Message   string
	cause     error
	published bool
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	if e.cause != nil {
		return e.Code + ": " + e.cause.Error()
	}
	return e.Code
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func newError(code, msg string, cause error) *Error {
	return &Error{Code: code, Message: msg, cause: cause}
}

// IsCode reports whether err wraps a *hostlock.Error with the given code.
func IsCode(err error, code string) bool {
	var target *Error
	return errors.As(err, &target) && target.Code == code
}

// WorkerProcess identifies one worker child process owned by a local service.
type WorkerProcess struct {
	PID        int64 `json:"pid"`
	StartTicks int64 `json:"start_ticks"`
}

// ServiceProcess identifies a local engine service process and its tracked worker processes.
type ServiceProcess struct {
	PID        int64           `json:"pid"`
	StartTicks int64           `json:"start_ticks"`
	Workers    []WorkerProcess `json:"workers"`
}

// LocalService binds host state to a local engine service and scope digest.
type LocalService struct {
	Definition  string         `json:"definition"`
	ScopeSHA256 string         `json:"scope_sha256"`
	Service     ServiceProcess `json:"service"`
}

// State is the full crash-persistent host state schema shared with Python HostLock.
type State struct {
	SchemaVersion     int           `json:"schema_version"`
	Dirty             bool          `json:"dirty"`
	DirtyToken        string        `json:"dirty_token,omitempty"`
	RunID             string        `json:"run_id,omitempty"`
	Kind              string        `json:"kind,omitempty"`
	Endpoint          string        `json:"endpoint,omitempty"`
	ServerPID         int64         `json:"server_pid,omitempty"`
	ProcessStartTicks int64         `json:"process_start_ticks,omitempty"`
	RequestID         string        `json:"request_id,omitempty"`
	LocalService      *LocalService `json:"local_service,omitempty"`
}

// Admission reports non-destructive host-lock and host-state admission readiness.
type Admission struct {
	Allowed    bool   `json:"allowed"`
	Reason     string `json:"reason"`
	Dirty      bool   `json:"dirty"`
	DirtyToken string `json:"dirty_token,omitempty"`
	RunID      string `json:"run_id,omitempty"`
}

func (s State) clone() State {
	out := s
	if s.LocalService != nil {
		out.LocalService = s.LocalService.clone()
	}
	return out
}

func (ls *LocalService) clone() *LocalService {
	if ls == nil {
		return nil
	}
	return &LocalService{
		Definition:  ls.Definition,
		ScopeSHA256: ls.ScopeSHA256,
		Service:     cloneServiceProcess(ls.Service),
	}
}

func cloneServiceProcess(svc ServiceProcess) ServiceProcess {
	workers := make([]WorkerProcess, len(svc.Workers))
	copy(workers, svc.Workers)
	return ServiceProcess{
		PID:        svc.PID,
		StartTicks: svc.StartTicks,
		Workers:    workers,
	}
}
