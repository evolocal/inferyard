// Package localnode implements InferYard's single-owner local node daemon (inferyardd),
// narrow SQLite WAL state store, fail-closed process supervision, host-lock admission,
// and framed RPC client/auto-start arbitration.
package localnode

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

const (
	maxRPCFrameBytes = 1 << 20

	// DefaultSocketName is the default Unix/AF_UNIX socket filename inside StateDir.
	DefaultSocketName = "node.sock"
	// DefaultLockName is the default single-instance lock filename inside StateDir.
	DefaultLockName = "node.lock"
	// DefaultDBName is the default SQLite WAL database filename inside StateDir.
	DefaultDBName = "node.db"
	// ExitCodeAlreadyRunning is the process exit code returned by inferyardd node serve
	// when another daemon instance already owns the instance lock.
	ExitCodeAlreadyRunning = 2

	ClientKindStudio = "studio"
	ClientKindCLI    = "cli"

	RetentionKeepOnExit    = "keep_on_exit"
	RetentionStopWithOwner = "stop_with_owner"

	ServiceStateStarting           = "starting"
	ServiceStateRunning            = "running"
	ServiceStateStopped            = "stopped"
	ServiceStateExited             = "exited"
	ServiceStateIdentityUnverified = "identity_unverified"

	JobStateQueued    = "queued"
	JobStateRunning   = "running"
	JobStateCompleted = "completed"
	JobStateCancelled = "cancelled"
)

var (
	// ErrAlreadyRunning indicates another inferyardd instance already owns the instance lock.
	ErrAlreadyRunning = errors.New("daemon_already_running")
	// ErrServiceAlreadyRunning indicates a service with the requested ID is already active.
	ErrServiceAlreadyRunning = errors.New("service_already_running")
	// ErrServiceStarting indicates a concurrent StartService reservation owns this service ID.
	ErrServiceStarting = errors.New("service_starting")
	// ErrServiceNotFound indicates no service record exists for the requested ID.
	ErrServiceNotFound = errors.New("service_not_found")
	// ErrServiceNotRunning indicates the requested service is not currently running.
	ErrServiceNotRunning = errors.New("service_not_running")
	// ErrIdentityUnverified indicates a process's OS identity could not be verified.
	ErrIdentityUnverified = errors.New("service_identity_unverified")
	// ErrJobNotFound indicates no job record exists for the requested ID.
	ErrJobNotFound = errors.New("job_not_found")
	// ErrJobAlreadyExists indicates a job with the requested ID already exists.
	ErrJobAlreadyExists = errors.New("job_already_exists")
	// ErrSocketPathTooLong indicates a Unix domain socket path exceeds sun_path limits.
	ErrSocketPathTooLong = errors.New("socket_path_too_long")
	// ErrCredentialArgumentForbidden indicates a service start attempted to pass credentials via CLI arguments.
	ErrCredentialArgumentForbidden = supervisor.ErrCredentialArgumentForbidden
	// ErrClientIDInUse indicates another live connection already owns the requested client_id.
	ErrClientIDInUse = errors.New("client_id_in_use")
)

// RPCRequest is a length-prefixed JSON envelope sent from client to daemon.
type RPCRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCResponse is a length-prefixed JSON envelope sent from daemon to client.
type RPCResponse struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Error  string          `json:"error,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

type RegisterClientParams struct {
	ClientID   string `json:"client_id"`
	ClientKind string `json:"client_kind"`
}

type RegisterClientResult struct {
	ClientID   string `json:"client_id"`
	ClientKind string `json:"client_kind"`
}

type StartServiceParams struct {
	ServiceID    string   `json:"service_id"`
	Family       string   `json:"family,omitempty"`
	Cmd          string   `json:"cmd"`
	Args         []string `json:"args,omitempty"`
	Env          []string `json:"env,omitempty"`
	Retention    string   `json:"retention"`
	AcquireLease bool     `json:"acquire_lease"`
	Endpoint     string   `json:"endpoint,omitempty"`
	Model        string   `json:"model,omitempty"`
	Engine       string   `json:"engine,omitempty"`
	Port         int      `json:"port,omitempty"`
	LogFile      string   `json:"log_file,omitempty"`
	ExtraArgs    []string `json:"extra_args,omitempty"`
	Origin       string   `json:"origin,omitempty"`
}

type LeaseParams struct {
	ServiceID string `json:"service_id"`
}

type LeaseResult struct {
	ServiceID    string   `json:"service_id"`
	LeaseHolders []string `json:"lease_holders"`
	Stopped      bool     `json:"stopped"`
}

type StopServiceParams struct {
	ServiceID string `json:"service_id"`
}

type EnqueueJobParams struct {
	JobID         string `json:"job_id"`
	OwnerClientID string `json:"owner_client_id,omitempty"`
}

type CancelJobParams struct {
	JobID string `json:"job_id"`
}

type ClientDisconnectParams struct {
	ClientID          string `json:"client_id"`
	StopOwnedServices bool   `json:"stop_owned_services"`
}

type ClientDisconnectResult struct {
	StoppedServiceIDs []string          `json:"stopped_service_ids"`
	FailedServices    map[string]string `json:"failed_services,omitempty"`
	CancelledJobIDs   []string          `json:"cancelled_job_ids"`
}

type ServiceRecord struct {
	ServiceID     string              `json:"service_id"`
	OwnerClientID string              `json:"owner_client_id"`
	OwnerKind     string              `json:"owner_kind"`
	Cmd           string              `json:"cmd"`
	Args          []string            `json:"args"`
	PID           int64               `json:"pid"`
	StartTicks    int64               `json:"start_ticks"`
	Retention     string              `json:"retention"`
	State         string              `json:"state"`
	Endpoint      string              `json:"endpoint,omitempty"`
	Model         string              `json:"model,omitempty"`
	Engine        string              `json:"engine,omitempty"`
	Port          int                 `json:"port,omitempty"`
	LogFile       string              `json:"log_file,omitempty"`
	Workers       []proctree.Identity `json:"workers,omitempty"`
	ExtraArgs     []string            `json:"extra_args,omitempty"`
	Origin        string              `json:"origin,omitempty"`
	Adopted       bool                `json:"adopted"`
	LeaseHolders  []string            `json:"lease_holders,omitempty"`
	CreatedAt     string              `json:"created_at"`
	UpdatedAt     string              `json:"updated_at"`
}

type JobRecord struct {
	JobID         string `json:"job_id"`
	OwnerClientID string `json:"owner_client_id"`
	OwnerKind     string `json:"owner_kind"`
	State         string `json:"state"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

type ListServicesResult struct {
	Services []ServiceRecord `json:"services"`
}

type ListJobsResult struct {
	Jobs []JobRecord `json:"jobs"`
}

type PingResult struct {
	PID         int64  `json:"pid"`
	StartTicks  int64  `json:"start_ticks"`
	Revision    uint64 `json:"revision"`
	DBIntegrity string `json:"db_integrity"`
}

// StatusResult summarizes live daemon ownership, SQLite integrity, resource counts, and host-lock admission.
type StatusResult struct {
	PID                 int64               `json:"pid"`
	StartTicks          int64               `json:"start_ticks"`
	Revision            uint64              `json:"revision"`
	StateDir            string              `json:"state_dir"`
	SocketPath          string              `json:"socket_path"`
	DBIntegrity         string              `json:"db_integrity"`
	ServiceCount        int                 `json:"service_count"`
	RunningServiceCount int                 `json:"running_service_count"`
	JobCount            int                 `json:"job_count"`
	QueuedJobCount      int                 `json:"queued_job_count"`
	HostLock            HostLockCheckResult `json:"host_lock"`
}

// WriteFrame writes a 4-byte big-endian length-prefixed JSON payload.
func WriteFrame(w io.Writer, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(payload) > maxRPCFrameBytes {
		return fmt.Errorf("rpc frame too large: %d bytes", len(payload))
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(payload)
	return err
}

// ReadFrame reads a 4-byte big-endian length-prefixed JSON payload into dst.
func ReadFrame(r io.Reader, dst any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > maxRPCFrameBytes {
		return fmt.Errorf("invalid rpc frame length: %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	return json.Unmarshal(buf, dst)
}
