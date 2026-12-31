package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"inferyard/internal/localnode"
	"inferyard/internal/logging"
)

func registerSelfServe() {
	localnode.RegisterSelfServeVersion(effectiveVersion())
	localnode.RegisterSelfServeArgs([]string{"_internal", "localnode-serve"})
}

func initLocalNodeDaemonLogging(stderr io.Writer) (*slog.Logger, func()) {
	cfg := logging.FromEnv("inferyard.localnode")
	if stderr != nil {
		cfg.Writer = stderr
	}
	logger, closer, err := logging.New(cfg)
	if err != nil {
		fallbackCfg := cfg
		fallbackCfg.FilePath = ""
		if fb, fbCloser, fbErr := logging.New(fallbackCfg); fbErr == nil {
			fb.Warn("daemon_log_file_open_failed", "path", cfg.FilePath, "error", err)
			logger, closer = fb, fbCloser
		} else {
			return logging.Nop(), func() {}
		}
	}
	prev := logging.Default()
	logging.SetDefault(logger)
	return logger, func() {
		logging.SetDefault(prev)
		_ = closer.Close()
	}
}

func runInternalLocalNodeServe(args []string) int {
	return runInternalLocalNodeServeWithIO(args, os.Stdout, os.Stderr)
}

func runInternalLocalNodeServeWithIO(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("_internal localnode-serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "daemon state directory")
	socketPath := fs.String("socket", "", "daemon socket path")
	hostLockDir := fs.String("host-lock-dir", "", "directory containing inferyard-host.lock and inferyard-host.state.json")
	idleTimeout := fs.Duration("idle-timeout", 0, "optional duration after which an idle daemon exits cleanly (e.g. 5m)")
	if fs.Parse(args) != nil {
		return 1
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "_internal localnode-serve: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 1
	}
	if *idleTimeout < 0 {
		_, _ = fmt.Fprintln(stderr, "invalid --idle-timeout: must be non-negative")
		return 1
	}
	resolvedDir := strings.TrimSpace(*stateDir)
	if resolvedDir == "" {
		var err error
		if resolvedDir, err = localnode.DefaultStateDir(); err != nil {
			_, _ = fmt.Fprintf(stderr, "resolve state dir: %v\n", err)
			return 1
		}
	}
	lockDir := cmp.Or(strings.TrimSpace(*hostLockDir), localnode.DefaultHostLockDir())
	logger, cleanupLog := initLocalNodeDaemonLogging(stderr)
	defer cleanupLog()
	ver := effectiveVersion()
	logger.Info("inferyard_localnode_starting",
		"version", ver, "protocol_version", localnode.CurrentProtocolVersion,
		"state_dir", resolvedDir, "socket_path", localnode.ResolveSocketPath(resolvedDir, *socketPath),
		"host_lock_dir", lockDir, "idle_timeout", idleTimeout.String(),
	)
	daemon, err := localnode.Start(localnode.Config{
		StateDir: resolvedDir, SocketPath: *socketPath, HostLockDir: lockDir,
		Version: ver, IdleTimeout: *idleTimeout, Logger: logger,
	})
	if err != nil {
		if errors.Is(err, localnode.ErrAlreadyRunning) {
			logger.Warn("inferyard_localnode_already_running", "state_dir", resolvedDir, "error", err)
			_, _ = fmt.Fprintln(stderr, err.Error())
			return localnode.ExitCodeAlreadyRunning
		}
		logger.Error("inferyard_localnode_start_failed", "state_dir", resolvedDir, "error", err)
		_, _ = fmt.Fprintf(stderr, "start localnode daemon: %v\n", err)
		return 1
	}
	logger.Info("inferyard_localnode_ready",
		"pid", os.Getpid(), "version", ver, "protocol_version", localnode.CurrentProtocolVersion,
		"socket_path", daemon.SocketPath(), "state_dir", resolvedDir,
	)
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{
		"ready": true, "pid": os.Getpid(), "version": ver,
		"protocol_version": localnode.CurrentProtocolVersion,
		"socket":           daemon.SocketPath(), "state_dir": resolvedDir,
	})
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		signal.Stop(sigCh)
		logger.Info("inferyard_localnode_stopping", "signal", sig.String(), "socket_path", daemon.SocketPath())
	case <-daemon.Done():
		signal.Stop(sigCh)
		logger.Info("inferyard_localnode_draining_complete", "socket_path", daemon.SocketPath())
	}
	if err := daemon.Close(); err != nil {
		logger.Error("inferyard_localnode_close_failed", "socket_path", daemon.SocketPath(), "error", err)
		_, _ = fmt.Fprintf(stderr, "close localnode daemon: %v\n", err)
		return 1
	}
	logger.Info("inferyard_localnode_stopped", "socket_path", daemon.SocketPath())
	return 0
}
