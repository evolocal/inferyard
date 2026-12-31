package localnode

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/supervisor/proctree"
)

const (
	CurrentProtocolVersion      = 1
	MinSupportedProtocolVersion = 1
)

var (
	ErrProtocolMismatch = errors.New("protocol_version_mismatch")
	ErrVersionMismatch  = errors.New("daemon_version_mismatch")
	ErrDaemonBusy       = errors.New("daemon_busy")
	ErrDaemonDraining   = errors.New("daemon_draining")
	ErrUnsafeSocketDir  = errors.New("unsafe_socket_dir")
	ErrPeerUIDMismatch  = errors.New("peer_uid_mismatch")
)

type (
	RegisterClientParams struct {
		ClientID           string `json:"client_id"`
		ClientKind         string `json:"client_kind"`
		ClientVersion      string `json:"client_version,omitempty"`
		MinProtocolVersion int    `json:"min_protocol_version,omitempty"`
		MaxProtocolVersion int    `json:"max_protocol_version,omitempty"`
	}
	ShutdownParams struct {
		Force  bool   `json:"force,omitempty"`
		Reason string `json:"reason,omitempty"`
	}
	ShutdownResult struct {
		Accepted       bool `json:"accepted"`
		ActiveServices int  `json:"active_services"`
		ActiveLeases   int  `json:"active_leases"`
		ActiveJobs     int  `json:"active_jobs"`
	}
)

func daemonCapabilities() []string {
	return []string{"handshake", "drain", "idle_exit", "stop_owned_override", "stop_unleased_same_kind", "discard_service", "ack_service_exit"}
}

func validateClientProtocol(minV, maxV int) (int, error) {
	if minV == 0 && maxV == 0 {
		return CurrentProtocolVersion, nil
	}
	if minV < 0 || maxV < 0 {
		return 0, fmt.Errorf("%w: client=[%d..%d] daemon=%d", ErrProtocolMismatch, minV, maxV, CurrentProtocolVersion)
	}
	if minV == 0 {
		minV = MinSupportedProtocolVersion
	}
	if maxV == 0 {
		maxV = minV
	}
	if minV > maxV || maxV < MinSupportedProtocolVersion || minV > CurrentProtocolVersion {
		return 0, fmt.Errorf("%w: client=[%d..%d] daemon=%d", ErrProtocolMismatch, minV, maxV, CurrentProtocolVersion)
	}
	return min(maxV, CurrentProtocolVersion), nil
}

func ValidateHandshake(ping PingResult, cfg DialConfig) error {
	return validateDaemonHandshake(ping, cfg)
}

func validateDaemonHandshake(ping PingResult, cfg DialConfig) error {
	minProto := cfg.MinProtocolVersion
	if minProto == 0 && (strings.TrimSpace(cfg.ExpectedVersion) != "" || strings.TrimSpace(cfg.DaemonBinary) != "") {
		minProto = MinSupportedProtocolVersion
	}
	if minProto > 0 && (ping.ProtocolVersion < minProto || ping.ProtocolVersion > CurrentProtocolVersion) {
		return fmt.Errorf("%w: daemon=%d want=[%d..%d]", ErrProtocolMismatch, ping.ProtocolVersion, minProto, CurrentProtocolVersion)
	}
	if want := strings.TrimSpace(cfg.ExpectedVersion); want != "" && strings.TrimSpace(ping.DaemonVersion) != want {
		return fmt.Errorf("%w: daemon=%q want=%q", ErrVersionMismatch, ping.DaemonVersion, want)
	}
	return nil
}

func (c *Client) RegisterClientWithHandshake(ctx context.Context, p RegisterClientParams) (RegisterClientResult, error) {
	if p.MinProtocolVersion == 0 && p.MaxProtocolVersion == 0 {
		p.MinProtocolVersion = CurrentProtocolVersion
		p.MaxProtocolVersion = CurrentProtocolVersion
	}
	return rpcCall[RegisterClientResult](c, ctx, "RegisterClient", p)
}

func (c *Client) Shutdown(ctx context.Context, p ShutdownParams) (ShutdownResult, error) {
	return rpcCall[ShutdownResult](c, ctx, "Shutdown", p)
}

func (d *Daemon) Done() <-chan struct{} {
	return d.closedCh
}

func (d *Daemon) handleShutdown(ctx context.Context, sess *connSession, p ShutdownParams) (ShutdownResult, error) {
	d.jobMu.Lock()
	defer d.jobMu.Unlock()
	jobs, err := d.store.ListJobs(ctx)
	if err != nil {
		return ShutdownResult{}, err
	}
	activeJobs := 0
	for _, j := range jobs {
		if j.State == JobStateQueued || j.State == JobStateRunning {
			activeJobs++
		}
	}
	d.mu.Lock()
	activeServices := len(d.starting) + d.untrackedStops
	activeLeases := 0
	for _, ms := range d.services {
		if ms.stopping || ms.rec.State == ServiceStateRunning || ms.rec.State == ServiceStateStarting {
			activeServices++
		}
		activeLeases += len(ms.leases)
	}
	if !p.Force && (activeServices > 0 || activeLeases > 0 || activeJobs > 0) {
		d.mu.Unlock()
		return ShutdownResult{
			Accepted:       false,
			ActiveServices: activeServices,
			ActiveLeases:   activeLeases,
			ActiveJobs:     activeJobs,
		}, fmt.Errorf("%w: services=%d leases=%d jobs=%d", ErrDaemonBusy, activeServices, activeLeases, activeJobs)
	}
	d.draining = true
	sess.triggerShutdown = true
	d.mu.Unlock()
	d.logger().Info("localnode_shutdown_accepted",
		"force", p.Force,
		"reason", strings.TrimSpace(p.Reason),
		"active_services", activeServices,
		"active_leases", activeLeases,
		"active_jobs", activeJobs,
	)
	return ShutdownResult{
		Accepted:       true,
		ActiveServices: activeServices,
		ActiveLeases:   activeLeases,
		ActiveJobs:     activeJobs,
	}, nil
}

func dialAndVerify(ctx context.Context, sockPath string, cfg DialConfig) (*Client, PingResult, error) {
	c, err := Dial(ctx, sockPath)
	if err != nil {
		return nil, PingResult{}, err
	}
	ping, err := c.Ping(ctx)
	if err != nil {
		_ = c.Close()
		return nil, PingResult{}, err
	}
	if hErr := validateDaemonHandshake(ping, cfg); hErr != nil {
		return c, ping, hErr
	}
	return c, ping, nil
}

func waitDaemonDown(ctx context.Context, stateDir, sockPath string, poll time.Duration, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	lockPath := ""
	if dir := cmp.Or(strings.TrimSpace(stateDir), filepath.Dir(sockPath)); dir != "" {
		lockPath = filepath.Join(dir, DefaultLockName)
	}
	for {
		c, err := Dial(ctx, sockPath)
		if err != nil {
			if lockPath == "" {
				return nil
			}
			if _, statErr := os.Stat(lockPath); statErr != nil {
				return nil
			}
			lock, lockErr := AcquireExclusiveLock(lockPath)
			if lockErr == nil {
				_ = lock.Close()
				return nil
			}
			if !errors.Is(lockErr, ErrAlreadyRunning) {
				return nil
			}
		} else {
			_ = c.Close()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timed out waiting for previous inferyardd at %s to exit", sockPath)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func EnsureDaemon(ctx context.Context, cfg DialConfig) (*Client, error) {
	sockPath := ResolveSocketPath(cfg.StateDir, cfg.SocketPath)
	if sockPath == "" {
		return nil, errors.New("socket path or state dir is required")
	}
	startTimeout := cmp.Or(cfg.StartTimeout, 5*time.Second)
	pollInterval := cmp.Or(cfg.PollInterval, 25*time.Millisecond)

	c, _, err := dialAndVerify(ctx, sockPath, cfg)
	if err == nil {
		return c, nil
	}
	if errors.Is(err, ErrProtocolMismatch) || errors.Is(err, ErrVersionMismatch) {
		if cfg.DaemonBinary == "" {
			_ = c.Close()
			return nil, err
		}
		_, shutErr := c.Shutdown(ctx, ShutdownParams{Force: false, Reason: "version_handoff"})
		_ = c.Close()
		if shutErr != nil {
			if strings.Contains(shutErr.Error(), ErrDaemonBusy.Error()) {
				return nil, fmt.Errorf("%w: %w (%s)", err, ErrDaemonBusy, shutErr.Error())
			}
			return nil, fmt.Errorf("%w: handoff shutdown failed: %v", err, shutErr)
		}
		if wErr := waitDaemonDown(ctx, cfg.StateDir, sockPath, pollInterval, min(startTimeout, 5*time.Second)); wErr != nil {
			return nil, fmt.Errorf("%w: %v", err, wErr)
		}
	} else if cfg.DaemonBinary == "" {
		return nil, err
	}

	serveArgs := cfg.DaemonServeArgs
	if len(serveArgs) == 0 {
		serveArgs = []string{"node", "serve"}
	}
	args := append(slices.Clone(serveArgs), "--state-dir", cmp.Or(cfg.StateDir, filepath.Dir(sockPath)), "--socket", sockPath)
	if cfg.HostLockDir != "" {
		args = append(args, "--host-lock-dir", cfg.HostLockDir)
	}
	if cfg.IdleTimeout > 0 {
		args = append(args, "--idle-timeout", cfg.IdleTimeout.String())
	}
	cmd := exec.Command(cfg.DaemonBinary, args...)
	if err := proctree.IsolateProcess(cmd); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	tctx, cancel := context.WithTimeout(ctx, startTimeout)
	ticker := time.NewTicker(pollInterval)
	defer func() { cancel(); ticker.Stop() }()
	for {
		c, _, lastErr := dialAndVerify(ctx, sockPath, cfg)
		if lastErr == nil {
			return c, nil
		}
		if c != nil {
			_ = c.Close()
		}
		if errors.Is(lastErr, ErrProtocolMismatch) || errors.Is(lastErr, ErrVersionMismatch) {
			return nil, lastErr
		}
		select {
		case <-tctx.Done():
			return nil, cmp.Or(ctx.Err(), fmt.Errorf("timed out waiting for inferyardd at %s: %w", sockPath, lastErr))
		case waitErr := <-waitCh:
			waitCh = nil
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == ExitCodeAlreadyRunning {
				continue
			}
			if c, _, dErr := dialAndVerify(ctx, sockPath, cfg); dErr == nil {
				return c, nil
			} else if c != nil {
				_ = c.Close()
				return nil, dErr
			}
			return nil, fmt.Errorf("inferyardd exited during auto-start: %v", waitErr)
		case <-ticker.C:
		}
	}
}
