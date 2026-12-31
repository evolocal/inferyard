package localnode

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"inferyard/internal/hostlock"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

const (
	maxRPCFrameBytes                                                      = 1 << 20
	DefaultSocketName, DefaultLockName, DefaultDBName                     = "node.sock", "node.lock", "node.db"
	ExitCodeAlreadyRunning                                                = 2
	ClientKindStudio, ClientKindCLI                                       = "studio", "cli"
	RetentionKeepOnExit, RetentionStopWithOwner                           = "keep_on_exit", "stop_with_owner"
	ServiceStateStarting, ServiceStateRunning, ServiceStateStopped        = "starting", "running", "stopped"
	ServiceStateExited, ServiceStateIdentityUnverified                    = "exited", "identity_unverified"
	JobStateQueued, JobStateRunning, JobStateCompleted, JobStateCancelled = "queued", "running", "completed", "cancelled"
)

var (
	ErrAlreadyRunning              = errors.New("daemon_already_running")
	ErrServiceAlreadyRunning       = errors.New("service_already_running")
	ErrServiceStarting             = errors.New("service_starting")
	ErrServiceNotFound             = errors.New("service_not_found")
	ErrServiceNotRunning           = errors.New("service_not_running")
	ErrIdentityUnverified          = errors.New("service_identity_unverified")
	ErrJobNotFound                 = errors.New("job_not_found")
	ErrJobAlreadyExists            = errors.New("job_already_exists")
	ErrSocketPathTooLong           = errors.New("socket_path_too_long")
	ErrCredentialArgumentForbidden = supervisor.ErrCredentialArgumentForbidden
	ErrClientIDInUse               = errors.New("client_id_in_use")
	CheckHostLockAdmission         = hostlock.CheckAdmission
	DefaultHostLockDir             = hostlock.DefaultDir
)

type (
	HostLockCheckResult = hostlock.Admission
	InstanceLock        struct{ file *os.File }
	rpcResp             struct {
		ID     string          `json:"id"`
		OK     bool            `json:"ok"`
		Error  string          `json:"error,omitempty"`
		Result json.RawMessage `json:"result,omitempty"`
	}
	RegisterClientResult struct {
		ClientID        string   `json:"client_id"`
		ClientKind      string   `json:"client_kind"`
		ProtocolVersion int      `json:"protocol_version,omitempty"`
		DaemonVersion   string   `json:"daemon_version,omitempty"`
		Capabilities    []string `json:"capabilities,omitempty"`
	}
	StartServiceParams struct {
		ServiceID        string   `json:"service_id"`
		Family           string   `json:"family,omitempty"`
		Cmd              string   `json:"cmd"`
		Args             []string `json:"args,omitempty"`
		Env              []string `json:"env,omitempty"`
		ReplaceEnv       bool     `json:"replace_env,omitempty"`
		WorkingDirectory string   `json:"working_directory,omitempty"`
		LANAccess        bool     `json:"lan_access,omitempty"`
		InitialState         string   `json:"initial_state,omitempty"`
		ReadyTimeoutMs       int64    `json:"ready_timeout_ms,omitempty"`
		SkipReadinessMonitor bool     `json:"skip_readiness_monitor,omitempty"`
		RequireMLXVLM        bool     `json:"require_mlx_vlm,omitempty"`
		Retention        string   `json:"retention"`
		AcquireLease bool     `json:"acquire_lease"`
		Endpoint         string   `json:"endpoint,omitempty"`
		Model            string   `json:"model,omitempty"`
		ServedModel      string   `json:"served_model,omitempty"`
		ContextSize      int64    `json:"context_size,omitempty"`
		Engine           string   `json:"engine,omitempty"`
		Port         int      `json:"port,omitempty"`
		LogFile      string   `json:"log_file,omitempty"`
		ExtraArgs    []string `json:"extra_args,omitempty"`
		Origin       string   `json:"origin,omitempty"`
	}
	LeaseResult struct {
		ServiceID    string   `json:"service_id"`
		LeaseHolders []string `json:"lease_holders"`
		Stopped      bool     `json:"stopped"`
	}
	ClientDisconnectParams struct {
		ClientID             string `json:"client_id"`
		StopOwnedServices    bool   `json:"stop_owned_services"`
		StopUnleasedSameKind bool   `json:"stop_unleased_same_kind,omitempty"`
	}
	ClientDisconnectResult struct {
		StoppedServiceIDs []string          `json:"stopped_service_ids"`
		FailedServices    map[string]string `json:"failed_services,omitempty"`
		CancelledJobIDs   []string          `json:"cancelled_job_ids"`
	}
	ServiceRecord struct {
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
		ServedModel   string              `json:"served_model,omitempty"`
		ContextSize   int64               `json:"context_size,omitempty"`
		RequireMLXVLM bool                `json:"require_mlx_vlm,omitempty"`
		Engine        string              `json:"engine,omitempty"`
		Port          int                 `json:"port,omitempty"`
		LogFile       string              `json:"log_file,omitempty"`
		Workers       []proctree.Identity `json:"workers,omitempty"`
		ExtraArgs     []string            `json:"extra_args,omitempty"`
		Origin        string              `json:"origin,omitempty"`
		Adopted       bool                `json:"adopted"`
		LeaseHolders  []string            `json:"lease_holders,omitempty"`
		ExitCode      *int                `json:"exit_code,omitempty"`
		ExitReason    string              `json:"exit_reason,omitempty"`
		ExitAcked     bool                `json:"exit_acked,omitempty"`
		CreatedAt     string              `json:"created_at"`
		UpdatedAt     string              `json:"updated_at"`
	}
	JobRecord struct {
		JobID         string `json:"job_id"`
		OwnerClientID string `json:"owner_client_id"`
		OwnerKind     string `json:"owner_kind"`
		State         string `json:"state"`
		CreatedAt     string `json:"created_at"`
		UpdatedAt     string `json:"updated_at"`
	}
	ListServicesResult struct {
		Services []ServiceRecord `json:"services"`
	}
	ListJobsResult struct {
		Jobs []JobRecord `json:"jobs"`
	}
	PingResult struct {
		PID             int64    `json:"pid"`
		StartTicks      int64    `json:"start_ticks"`
		Revision        uint64   `json:"revision"`
		DBIntegrity     string   `json:"db_integrity"`
		ProtocolVersion int      `json:"protocol_version,omitempty"`
		DaemonVersion   string   `json:"daemon_version,omitempty"`
		Capabilities    []string `json:"capabilities,omitempty"`
	}
	StatusResult struct {
		PID                 int64               `json:"pid"`
		StartTicks          int64               `json:"start_ticks"`
		Revision            uint64              `json:"revision"`
		ProtocolVersion     int                 `json:"protocol_version,omitempty"`
		DaemonVersion       string              `json:"daemon_version,omitempty"`
		Capabilities        []string            `json:"capabilities,omitempty"`
		StateDir            string              `json:"state_dir"`
		SocketPath          string              `json:"socket_path"`
		DBIntegrity         string              `json:"db_integrity"`
		ServiceCount        int                 `json:"service_count"`
		RunningServiceCount int                 `json:"running_service_count"`
		JobCount            int                 `json:"job_count"`
		QueuedJobCount      int                 `json:"queued_job_count"`
		HostLock            HostLockCheckResult `json:"host_lock"`
	}
	DialConfig struct {
		StateDir, SocketPath, HostLockDir, DaemonBinary string
		DaemonServeArgs                                 []string
		ClientID, ClientKind                            string
		ExpectedVersion                                 string
		MinProtocolVersion                              int
		IdleTimeout                                     time.Duration
		StartTimeout, PollInterval                      time.Duration
	}
	Client struct {
		conn net.Conn
		sc   *bufio.Scanner
		mu   sync.Mutex
		seq  uint64
	}
)

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func (l *InstanceLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	proctree.UnlockFile(l.file)
	err := l.file.Close()
	l.file = nil
	return err
}
func newLineScanner(c net.Conn) *bufio.Scanner {
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 4096), maxRPCFrameBytes)
	return sc
}
func writeJSONLine(c net.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil || len(b) > maxRPCFrameBytes {
		return cmp.Or(err, fmt.Errorf("rpc frame too large: %d", len(b)))
	}
	_, err = c.Write(append(b, '\n'))
	return err
}

func DefaultStateDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("INFERYARD_NODE_STATE_DIR")); env != "" {
		return filepath.Clean(env), nil
	}
	if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); runtime.GOOS == "windows" && base != "" {
		return filepath.Join(base, "InferYard", "node"), nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".inferyard", "node"), err
}

func ResolveSocketPath(stateDir, socket string) string {
	s := strings.TrimSpace(socket)
	if s == "" {
		if stateDir == "" {
			return ""
		}
		cleanState := filepath.Clean(stateDir)
		candidate := filepath.Join(cleanState, DefaultSocketName)
		limit := min(maxSunPath, 100)
		if len(candidate) >= limit {
			sum := sha256.Sum256([]byte(cleanState))
			short := filepath.Join(os.TempDir(), "iyd-"+hex.EncodeToString(sum[:6]), DefaultSocketName)
			if runtime.GOOS != "windows" && len(short) >= limit {
				short = filepath.Join("/tmp", "iyd-"+hex.EncodeToString(sum[:6]), DefaultSocketName)
			}
			return short
		}
		return candidate
	}
	if stateDir == "" || filepath.IsAbs(s) || strings.ContainsAny(s, string(filepath.Separator)+"/") {
		return filepath.Clean(s)
	}
	return filepath.Join(stateDir, s)
}

func listenTransport(stateDir, sockPath string) (net.Listener, string, error) {
	if sockPath == "" {
		return nil, "", errors.New("socket path is required")
	}
	if len(sockPath) >= maxSunPath {
		return nil, "", fmt.Errorf("%w: %d >= %d", ErrSocketPathTooLong, len(sockPath), maxSunPath)
	}
	sockDir := filepath.Dir(sockPath)
	if _, err := os.Lstat(sockDir); os.IsNotExist(err) {
		if err = ensurePrivateDir(sockDir); err != nil {
			return nil, "", err
		}
	} else if err != nil {
		return nil, "", fmt.Errorf("%w: %s: %v", ErrUnsafeSocketDir, sockDir, err)
	}
	if err := validateSocketDir(sockDir); err != nil {
		return nil, "", err
	}
	if info, err := os.Lstat(sockPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, "", fmt.Errorf("refusing to unlink non-socket: %s", sockPath)
		}
		if filepath.Clean(sockDir) != filepath.Clean(stateDir) {
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			conn, dErr := (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			cancel()
			if dErr == nil {
				_ = conn.Close()
				return nil, "", fmt.Errorf("%w: live listener at %s", ErrAlreadyRunning, sockPath)
			}
			if errors.Is(dErr, os.ErrPermission) {
				return nil, "", dErr
			}
		}
		if err = os.Remove(sockPath); err != nil {
			return nil, "", err
		}
	} else if !os.IsNotExist(err) {
		return nil, "", err
	}
	ln, err := net.Listen("unix", sockPath)
	if err == nil && chmodSocket(sockPath) != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, "", errors.New("chmod socket failed")
	}
	return ln, sockPath, err
}

func Dial(ctx context.Context, sockPath string) (*Client, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, sc: newLineScanner(conn)}, nil
}

func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.conn.Close() })
	c.seq++
	err := writeJSONLine(c.conn, struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}{fmt.Sprintf("req-%d", c.seq), method, params})
	var resp rpcResp
	if err == nil && !c.sc.Scan() {
		err = cmp.Or(c.sc.Err(), errors.New("rpc eof"))
	} else if err == nil {
		err = json.Unmarshal(c.sc.Bytes(), &resp)
	}
	stop()
	if err != nil {
		if ctx.Err() != nil {
			_ = c.conn.Close()
			return ctx.Err()
		}
		return err
	}
	if !resp.OK {
		return fmt.Errorf("rpc %s: %s", method, resp.Error)
	}
	if out != nil && len(resp.Result) > 0 {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

func rpcCall[T any](c *Client, ctx context.Context, method string, params any) (out T, err error) {
	return out, c.Call(ctx, method, params, &out)
}
func (c *Client) Ping(ctx context.Context) (PingResult, error) {
	return rpcCall[PingResult](c, ctx, "Ping", nil)
}
func (c *Client) Status(ctx context.Context) (StatusResult, error) {
	return rpcCall[StatusResult](c, ctx, "Status", nil)
}
func (c *Client) RegisterClient(ctx context.Context, id, kind string) (RegisterClientResult, error) {
	return c.RegisterClientWithHandshake(ctx, RegisterClientParams{
		ClientID:           id,
		ClientKind:         kind,
		MinProtocolVersion: CurrentProtocolVersion,
		MaxProtocolVersion: CurrentProtocolVersion,
	})
}
func (c *Client) StartService(ctx context.Context, p StartServiceParams) (ServiceRecord, error) {
	return rpcCall[ServiceRecord](c, ctx, "StartService", p)
}
func (c *Client) MarkServiceReady(ctx context.Context, id string, pid, startTicks int64) (ServiceRecord, error) {
	return rpcCall[ServiceRecord](c, ctx, "MarkServiceReady", map[string]any{"service_id": id, "pid": pid, "start_ticks": startTicks})
}
func (c *Client) AcquireLease(ctx context.Context, id string) (LeaseResult, error) {
	return rpcCall[LeaseResult](c, ctx, "AcquireLease", map[string]string{"service_id": id})
}
func (c *Client) ReleaseLease(ctx context.Context, id string) (LeaseResult, error) {
	return rpcCall[LeaseResult](c, ctx, "ReleaseLease", map[string]string{"service_id": id})
}
func (c *Client) StopService(ctx context.Context, id string) (ServiceRecord, error) {
	return rpcCall[ServiceRecord](c, ctx, "StopService", map[string]string{"service_id": id})
}
func (c *Client) DiscardService(ctx context.Context, id string) (ServiceRecord, error) {
	return rpcCall[ServiceRecord](c, ctx, "DiscardService", map[string]string{"service_id": id})
}
func (c *Client) AckServiceExit(ctx context.Context, id string, pid, startTicks int64) (bool, error) {
	var res struct {
		Acknowledged bool `json:"acknowledged"`
	}
	err := c.Call(ctx, "AckServiceExit", map[string]any{"service_id": id, "pid": pid, "start_ticks": startTicks}, &res)
	return res.Acknowledged, err
}
func (c *Client) EnqueueJob(ctx context.Context, jobID, ownerID string) (JobRecord, error) {
	return rpcCall[JobRecord](c, ctx, "EnqueueJob", map[string]string{"job_id": jobID, "owner_client_id": ownerID})
}
func (c *Client) CancelJob(ctx context.Context, jobID string) (JobRecord, error) {
	return rpcCall[JobRecord](c, ctx, "CancelJob", map[string]string{"job_id": jobID})
}
func (c *Client) CheckHostLock(ctx context.Context) (HostLockCheckResult, error) {
	return rpcCall[HostLockCheckResult](c, ctx, "CheckHostLock", nil)
}
func (c *Client) ClientDisconnect(ctx context.Context, clientID string, stopOwned bool) (ClientDisconnectResult, error) {
	return c.ClientDisconnectWithOptions(ctx, ClientDisconnectParams{ClientID: clientID, StopOwnedServices: stopOwned})
}
func (c *Client) ClientDisconnectWithOptions(ctx context.Context, p ClientDisconnectParams) (ClientDisconnectResult, error) {
	return rpcCall[ClientDisconnectResult](c, ctx, "ClientDisconnect", p)
}
func (c *Client) ListServices(ctx context.Context) ([]ServiceRecord, error) {
	r, err := rpcCall[ListServicesResult](c, ctx, "ListServices", nil)
	return r.Services, err
}
func (c *Client) ListJobs(ctx context.Context) ([]JobRecord, error) {
	r, err := rpcCall[ListJobsResult](c, ctx, "ListJobs", nil)
	return r.Jobs, err
}
