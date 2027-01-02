package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"inferyard/internal/logging"
	"inferyard/internal/localnode"
	"inferyard/studio/internal/remotenode"
)

func initDaemonLogging(component string, stderr io.Writer) (*slog.Logger, func()) {
	cfg := logging.FromEnv(component)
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

type hubListFlag struct{ addrs []string }

func (f *hubListFlag) String() string { return strings.Join(f.addrs, ",") }
func (f *hubListFlag) Set(raw string) error {
	normalized, err := remotenode.NormalizeHubAddrsInput([]string{raw})
	if err != nil {
		return err
	}
	f.addrs = append(f.addrs, normalized...)
	return nil
}

func runNodeCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printNodeUsage(stderr)
		return 1
	}
	switch args[0] {
	case "serve":
		return runNodeServe(args[1:], stdout, stderr)
	case "shutdown":
		return runNodeShutdown(args[1:], stdout, stderr)
	case "join":
		return runNodeJoin(args[1:], stdout, stderr)
	case "connect":
		return runNodeConnect(args[1:], stderr)
	case "autostart":
		return runNodeAutostart(args[1:], stdout, stderr)
	default:
		printNodeUsage(stderr)
		return 1
	}
}

func printNodeUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage:
  inferyardd node serve [--state-dir DIR] [--socket PATH] [--host-lock-dir DIR] [--idle-timeout DURATION]
  inferyardd node shutdown [--state-dir DIR] [--socket PATH] [--force] [--reason TEXT]
  inferyardd node join [CODE] [--code CODE] [--hub HOST:PORT]... [--tsnet] [--tsnet-control-url URL] [--ca-sha256 HEX] [--state-dir DIR] [--no-autostart] [--json]
  inferyardd node connect [--state-dir DIR] [--hub HOST:PORT]
  inferyardd node autostart <install|uninstall> [--state-dir DIR] [--json]
`)
}

func runNodeShutdown(args []string, stdout, stderr io.Writer) int {
	fs, stateDir, socketPath := newDaemonFlagSet("node shutdown", stderr)
	force := fs.Bool("force", false, "force shutdown even when active services, leases, or jobs exist")
	reason := fs.String("reason", "cli_shutdown", "optional shutdown reason recorded by daemon")
	if fs.Parse(args) != nil {
		return 1
	}
	return withDaemonClient(*stateDir, *socketPath, "shutdown", stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
		return c.Shutdown(ctx, localnode.ShutdownParams{Force: *force, Reason: strings.TrimSpace(*reason)})
	})
}

func runNodeServe(args []string, stdout, stderr io.Writer) int {
	fs, stateDir, socketPath := newDaemonFlagSet("node serve", stderr)
	hostLockDir := fs.String("host-lock-dir", "", "directory containing inferyard-host.lock and inferyard-host.state.json")
	idleTimeout := fs.Duration("idle-timeout", 0, "optional duration after which an idle daemon exits cleanly (e.g. 5m)")
	if fs.Parse(args) != nil {
		return 1
	}
	if *idleTimeout < 0 {
		return failf(stderr, 1, "invalid --idle-timeout: must be non-negative")
	}
	resolvedDir, err := resolveStateDir(*stateDir)
	if err != nil {
		return failf(stderr, 1, "resolve state dir: %v", err)
	}
	lockDir := strings.TrimSpace(*hostLockDir)
	if lockDir == "" {
		lockDir = localnode.DefaultHostLockDir()
	}
	logger, cleanupLog := initDaemonLogging("inferyardd.localnode", stderr)
	defer cleanupLog()
	ver := effectiveVersion()
	logger.Info("inferyardd_localnode_starting",
		"version", ver,
		"protocol_version", localnode.CurrentProtocolVersion,
		"state_dir", resolvedDir,
		"socket_path", localnode.ResolveSocketPath(resolvedDir, *socketPath),
		"host_lock_dir", lockDir,
		"idle_timeout", idleTimeout.String(),
	)
	daemon, err := localnode.Start(localnode.Config{
		StateDir: resolvedDir, SocketPath: *socketPath, HostLockDir: lockDir,
		Version: ver, IdleTimeout: *idleTimeout, Logger: logger,
	})
	if err != nil {
		if errors.Is(err, localnode.ErrAlreadyRunning) {
			logger.Warn("inferyardd_localnode_already_running", "state_dir", resolvedDir, "error", err)
			return failf(stderr, localnode.ExitCodeAlreadyRunning, "%s", err.Error())
		}
		logger.Error("inferyardd_localnode_start_failed", "state_dir", resolvedDir, "error", err)
		return failf(stderr, 1, "start inferyardd: %v", err)
	}
	logger.Info("inferyardd_localnode_ready", "pid", os.Getpid(), "version", ver, "protocol_version", localnode.CurrentProtocolVersion, "socket_path", daemon.SocketPath(), "state_dir", resolvedDir)
	_ = emitJSON(stdout, stderr, "ready", map[string]any{
		"ready": true, "pid": os.Getpid(), "version": ver, "protocol_version": localnode.CurrentProtocolVersion,
		"socket": daemon.SocketPath(), "state_dir": resolvedDir,
	})
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		signal.Stop(sigCh)
		logger.Info("inferyardd_localnode_stopping", "signal", sig.String(), "socket_path", daemon.SocketPath())
		if err := daemon.Close(); err != nil {
			logger.Error("inferyardd_localnode_close_failed", "socket_path", daemon.SocketPath(), "error", err)
			return failf(stderr, 1, "close inferyardd: %v", err)
		}
	case <-daemon.Done():
		signal.Stop(sigCh)
		logger.Info("inferyardd_localnode_draining_complete", "socket_path", daemon.SocketPath())
		if err := daemon.Close(); err != nil {
			logger.Error("inferyardd_localnode_close_failed", "socket_path", daemon.SocketPath(), "error", err)
			return failf(stderr, 1, "close inferyardd: %v", err)
		}
	}
	logger.Info("inferyardd_localnode_stopped", "socket_path", daemon.SocketPath())
	return 0
}

func runNodeConnect(args []string, stderr io.Writer) int {
	var stateDir string
	var hubs hubListFlag
	fs := flag.NewFlagSet("node connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&stateDir, "state-dir", "", "node state directory (defaults to INFERYARD_NODE_STATE_DIR or ~/.inferyard/node)")
	fs.Var(&hubs, "hub", "override Hub host:port (repeatable or comma-separated)")
	if fs.Parse(args) != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return failf(stderr, 1, "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	resolvedDir, err := remotenode.ResolveStateDir(stateDir)
	if err != nil {
		return failf(stderr, 1, "resolve state dir: %v", err)
	}
	logger, cleanupLog := initDaemonLogging("inferyardd.remotenode", stderr)
	defer cleanupLog()
	logger.Info("inferyardd_remotenode_starting",
		"version", effectiveVersion(),
		"state_dir", resolvedDir,
		"hub_overrides", hubs.addrs,
	)
	agent, err := remotenode.NewAgent(remotenode.AgentOptions{StateDir: resolvedDir, HubAddrs: hubs.addrs, CLIVersion: effectiveVersion(), Logger: logger})
	if err != nil {
		logger.Error("inferyardd_remotenode_init_failed", "state_dir", resolvedDir, "error", err)
		if errors.Is(err, remotenode.ErrNodeCertRevoked) {
			return failf(stderr, remotenode.ExitCodeNodeCertRevoked, "remote node agent: %v", err)
		}
		return failf(stderr, 1, "init remote node agent: %v", err)
	}
	defer func() { _ = agent.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := agent.Run(ctx); err != nil {
		logger.Error("inferyardd_remotenode_failed", "state_dir", resolvedDir, "error", err)
		if errors.Is(err, remotenode.ErrNodeCertRevoked) {
			return failf(stderr, remotenode.ExitCodeNodeCertRevoked, "remote node agent: %v", err)
		}
		return failf(stderr, 1, "remote node agent: %v", err)
	}
	logger.Info("inferyardd_remotenode_stopped", "state_dir", resolvedDir)
	return 0
}

var joinValueFlags = map[string]bool{
	"-code": true, "--code": true, "-hub": true, "--hub": true,
	"-tsnet-control-url": true, "--tsnet-control-url": true,
	"-ca-sha256": true, "--ca-sha256": true, "-discover-port": true, "--discover-port": true,
	"-state-dir": true, "--state-dir": true, "-source-hint": true, "--source-hint": true,
}

func splitJoinArgs(args []string) (flagArgs, positional []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return flagArgs, append(positional, args[i+1:]...)
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flagArgs = append(flagArgs, arg)
			if !strings.Contains(arg, "=") && joinValueFlags[arg] && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		positional = append(positional, arg)
	}
	return flagArgs, positional
}

func resolveJoinCode(positional, flagCode string) (string, error) {
	if positional == "" && flagCode == "" {
		return "", errors.New("pairing code is required")
	}
	if positional == "" {
		return remotenode.NormalizePairCode(flagCode)
	}
	a, err := remotenode.NormalizePairCode(positional)
	if err != nil || flagCode == "" {
		return a, err
	}
	b, err := remotenode.NormalizePairCode(flagCode)
	if err != nil {
		return "", err
	}
	if a != b {
		return "", errors.New("conflicting pairing codes")
	}
	return b, nil
}

func runNodeJoin(args []string, stdout, stderr io.Writer) int {
	var code, caSHA256, stateDir, sourceHint, tsnetControlURL string
	var discoverPort int
	var useTSNet, noAutostart, jsonOutput bool
	var hubs hubListFlag

	flagArgs, positional := splitJoinArgs(args)
	fs := flag.NewFlagSet("node join", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&code, "code", "", "six-digit one-time pairing code")
	fs.Var(&hubs, "hub", "optional Studio hub host:port (repeatable or comma-separated)")
	fs.BoolVar(&useTSNet, "tsnet", false, "connect across networks using embedded Tailscale (tsnet)")
	fs.StringVar(&tsnetControlURL, "tsnet-control-url", "", "optional custom Tailscale/Headscale control server URL")
	fs.StringVar(&caSHA256, "ca-sha256", "", "optional pinned root CA SPKI SHA-256 fingerprint")
	fs.IntVar(&discoverPort, "discover-port", 0, "optional UDP discovery port override (1..65535)")
	fs.StringVar(&stateDir, "state-dir", "", "node credential and runtime state directory")
	fs.BoolVar(&noAutostart, "no-autostart", false, "skip installing per-user autostart after pairing")
	fs.StringVar(&sourceHint, "source-hint", "", "optional source network hint (Tailscale, LAN, SSH)")
	fs.BoolVar(&jsonOutput, "json", false, "output result as JSON")
	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	positional = append(positional, fs.Args()...)
	if len(positional) > 1 {
		return failf(stderr, 2, "unexpected arguments: %s", strings.Join(positional[1:], " "))
	}
	posCode := ""
	if len(positional) == 1 {
		posCode = strings.TrimSpace(positional[0])
	}
	normCode, err := resolveJoinCode(posCode, strings.TrimSpace(code))
	if err != nil {
		return failf(stderr, 2, "%v", err)
	}
	discoverSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "discover-port" {
			discoverSet = true
		}
	})
	if discoverSet && (discoverPort < 1 || discoverPort > 65535) {
		return failf(stderr, 2, "invalid --discover-port: must be in 1..65535")
	}
	if sourceHint != "" && sourceHint != "Tailscale" && sourceHint != "LAN" && sourceHint != "SSH" {
		return failf(stderr, 2, "invalid --source-hint %q: must be Tailscale, LAN, or SSH", sourceHint)
	}
	if trimmedCA := strings.TrimSpace(caSHA256); trimmedCA != "" {
		if caSHA256, err = remotenode.NormalizeFingerprint(trimmedCA); err != nil {
			return failf(stderr, 2, "%v", err)
		}
	}
	resolvedDir, err := remotenode.ResolveStateDir(stateDir)
	if err != nil {
		return failf(stderr, 2, "resolve state dir: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	joinOpts := remotenode.JoinOptions{
		Code: normCode, Hubs: hubs.addrs, CASha256: caSHA256, StateDir: resolvedDir,
		UseTSNet: useTSNet, TSNetControlURL: strings.TrimSpace(tsnetControlURL),
		NoAutostart: noAutostart, SourceHint: sourceHint, DiscoverPort: discoverPort, CLIVersion: effectiveVersion(),
		OnTSNetAuthURL: func(authURL string) {
			_, _ = fmt.Fprintf(stderr, "Authorize this machine in Tailscale:\n  %s\n", authURL)
		},
	}
	if !noAutostart {
		joinOpts.AutostartManager = remotenode.NewAutostartManager(resolvedDir)
	}
	result, err := nodeJoinFn(ctx, joinOpts)
	if err != nil {
		code, msg := formatNodeJoinError(err)
		return failf(stderr, code, "%s", msg)
	}
	if jsonOutput {
		return emitJSON(stdout, stderr, "join result", result)
	}
	_, _ = fmt.Fprintf(stdout, "Paired node %s (state: %s, hubs: %s, autostart: %s)\n",
		result.NodeID, result.StateDir, strings.Join(result.HubAddrs, ","), result.Autostart.Mode)
	return 0
}

func runNodeAutostart(args []string, stdout, stderr io.Writer) int {
	const usage = "usage:\n  inferyardd node autostart install [--state-dir DIR] [--json]\n  inferyardd node autostart uninstall [--state-dir DIR] [--json]\n"
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	action := args[0]
	if action == "-h" || action == "--help" || action == "help" {
		_, _ = fmt.Fprint(stdout, usage)
		return 0
	}
	if action != "install" && action != "uninstall" {
		_, _ = fmt.Fprintf(stderr, "unknown autostart action: %s\n%s", action, usage)
		return 2
	}
	fs := flag.NewFlagSet("node autostart "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "node credential and runtime state directory")
	jsonOutput := fs.Bool("json", false, "output result as JSON")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		return failf(stderr, 2, "unexpected arguments: %v", fs.Args())
	}
	resolvedDir, err := remotenode.ResolveStateDir(*stateDir)
	if err != nil {
		return failf(stderr, 2, "resolve state dir: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	mgr := remotenode.NewAutostartManager(resolvedDir)
	var res any
	var msg string
	if action == "install" {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			return failf(stderr, 1, "resolve inferyardd executable: %v", exeErr)
		}
		installRes, err := mgr.Install(ctx, remotenode.AutostartInstallOptions{
			Activate: true, Command: []string{filepath.Clean(exe), "node", "connect", "--state-dir", resolvedDir},
		})
		if err != nil {
			return failf(stderr, 1, "install autostart: %v", err)
		}
		if err := remotenode.WriteAutostartMarker(resolvedDir, installRes); err != nil {
			return failf(stderr, 1, "write autostart marker: %v", err)
		}
		res, msg = installRes, fmt.Sprintf("Installed autostart (%s)\n", installRes.Mode)
	} else {
		uninstRes, err := mgr.Uninstall(ctx, true)
		if err != nil {
			return failf(stderr, 1, "uninstall autostart: %v", err)
		}
		res, msg = uninstRes, "Uninstalled autostart\n"
	}
	if *jsonOutput {
		return emitJSON(stdout, stderr, "autostart result", res)
	}
	_, _ = fmt.Fprint(stdout, msg)
	return 0
}
