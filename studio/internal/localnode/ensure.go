package localnode

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"

	"inferyard/internal/supervisor/proctree"
)

const (
	defaultEnsureStartTimeout = 5 * time.Second
	defaultEnsurePollInterval = 25 * time.Millisecond
)

// DialConfig configures dialing or detached auto-starting of the local inferyardd daemon.
type DialConfig struct {
	StateDir     string
	SocketPath   string
	HostLockDir  string
	DaemonBinary string
	ClientID     string
	ClientKind   string
	StartTimeout time.Duration
	PollInterval time.Duration
}

// EnsureDaemon dials SocketPath and verifies Ping; if absent or connection refused and
// DaemonBinary is configured, it spawns a detached `inferyardd node serve` process and
// polls Ping until ready. Concurrent callers arbitrate cleanly via node.lock: losing
// spawns exit with ExitCodeAlreadyRunning (2) while their callers connect to the winner.
func EnsureDaemon(ctx context.Context, cfg DialConfig) (*Client, error) {
	sockPath := ResolveSocketPath(cfg.StateDir, cfg.SocketPath)
	if sockPath == "" {
		return nil, fmt.Errorf("socket path or state dir is required")
	}
	client, dialErr := dialAndPing(ctx, sockPath)
	if dialErr == nil {
		return client, nil
	}
	if cfg.DaemonBinary == "" {
		return nil, dialErr
	}
	waitCh, err := spawnDetachedDaemon(cfg, sockPath)
	if err != nil {
		return nil, err
	}
	return waitForDaemonReady(ctx, sockPath, cfg, waitCh)
}

func dialAndPing(ctx context.Context, sockPath string) (*Client, error) {
	c, err := Dial(ctx, sockPath)
	if err != nil {
		return nil, err
	}
	if _, err := c.Ping(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func spawnDetachedDaemon(cfg DialConfig, sockPath string) (<-chan error, error) {
	stateDir := cfg.StateDir
	if stateDir == "" {
		stateDir = filepath.Dir(sockPath)
	}
	args := []string{"node", "serve", "--state-dir", stateDir, "--socket", sockPath}
	if cfg.HostLockDir != "" {
		args = append(args, "--host-lock-dir", cfg.HostLockDir)
	}
	cmd := exec.Command(cfg.DaemonBinary, args...)
	if err := proctree.IsolateProcess(cmd); err != nil {
		return nil, fmt.Errorf("isolate inferyardd: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("spawn inferyardd: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	return waitCh, nil
}

func waitForDaemonReady(ctx context.Context, sockPath string, cfg DialConfig, waitCh <-chan error) (*Client, error) {
	timeout := cfg.StartTimeout
	if timeout <= 0 {
		timeout = defaultEnsureStartTimeout
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = defaultEnsurePollInterval
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	var lastErr error
	for {
		if c, err := dialAndPing(ctx, sockPath); err == nil {
			return c, nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("timed out waiting for inferyardd at %s: %w", sockPath, lastErr)
		case waitErr := <-waitCh:
			waitCh = nil
			if c, err := handleSpawnExit(ctx, sockPath, waitErr); c != nil || err != nil {
				return c, err
			}
		case <-ticker.C:
		}
	}
}

func handleSpawnExit(ctx context.Context, sockPath string, waitErr error) (*Client, error) {
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == ExitCodeAlreadyRunning {
		return nil, nil
	}
	if c, err := dialAndPing(ctx, sockPath); err == nil {
		return c, nil
	}
	if waitErr == nil {
		return nil, fmt.Errorf("inferyardd exited unexpectedly before serving")
	}
	return nil, fmt.Errorf("inferyardd exited during auto-start: %w", waitErr)
}
